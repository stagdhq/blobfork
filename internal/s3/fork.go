package s3

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/stagdhq/blobfork/internal/telemetry"
)

// Config is what a fork needs: versitygw, the credentials the app signs with,
// and the buckets to fork with the layers under them.
type Config struct {
	// Versitygw is versitygw's endpoint, e.g. http://127.0.0.1:7070, with
	// the app's credentials as its root account: it checks the app's
	// signatures, so a request it answers 404 is one the app may read
	// through.
	Versitygw string

	// Credentials and Region are what the app signs with, and blobfork too.
	Credentials aws.Credentials
	Region      string

	// TrustForwardedHost takes the host the app signed for from
	// X-Forwarded-Host, for blobfork behind a proxy that sets it and passes
	// on a host of its own. Only behind one: anyone reaching blobfork
	// directly could set it.
	TrustForwardedHost bool

	// Buckets are the forked buckets by their names in versitygw, usually the
	// real ones', each with the real bucket under it.
	Buckets map[string]Layer

	// CORS is the origins a browser may reach the fork from ("*" for any),
	// for each bucket's CORS rule. None leaves the buckets' rules as they
	// are.
	CORS []string

	Log *slog.Logger
}

// Fork is the proxy: requests pass through to versitygw, and those on a forked
// bucket that the fork can't answer alone are answered with the lower layer.
type Fork struct {
	Config

	buckets map[string]*forked
	hidden  *Bucket
	proxy   *httputil.ReverseProxy
}

// forked is one bucket blobfork forks: the fork's, in versitygw, and the real one
// under it.
type forked struct {
	name    string
	lower   Layer
	upper   *Bucket
	markers *markers
}

// HealthPath answers 200 when blobfork is up and its emulator answers, for
// a health check (blobfork <front> health). An account or bucket name can't
// have a "_", so it's no one's.
const HealthPath = "/_blobfork/health"

// HiddenBucket holds the delete markers, where the app's listings don't see
// them. blobfork leaves it out of ListBuckets.
const HiddenBucket = "blobfork-deleted"

// New makes a fork: it waits for versitygw, makes the forked buckets and the
// hidden one if they aren't there, and reads the delete markers.
func New(ctx context.Context, cfg Config) (*Fork, error) {
	target, err := url.Parse(strings.TrimRight(cfg.Versitygw, "/"))
	if err != nil {
		return nil, fmt.Errorf("versitygw: %w", err)
	}

	bucket := func(name string) *Bucket {
		return &Bucket{
			Endpoint:    target.String(),
			Name:        name,
			Region:      cfg.Region,
			PathStyle:   true,
			Credentials: cfg.Credentials,
		}
	}

	if len(cfg.Buckets) == 0 {
		return nil, errors.New("no bucket to fork")
	}

	f := &Fork{
		Config:  cfg,
		buckets: map[string]*forked{},
		hidden:  bucket(HiddenBucket),
	}

	for name, lower := range cfg.Buckets {
		if name == HiddenBucket {
			return nil, fmt.Errorf("%s is blobfork's own bucket", name)
		}

		f.buckets[name] = &forked{name: name, lower: timed{Layer: lower, bucket: name}, upper: bucket(name)}
	}

	f.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)

			// SigV4 signs the host: versitygw checks the app's. Rewrite drops
			// the X-Forwarded headers on the way.
			r.Out.Host = r.In.Host
		},
		Transport:      telemetry.Transport(http.DefaultTransport),
		ModifyResponse: f.modify,
		ErrorHandler:   f.fail,
	}

	if err := f.start(ctx); err != nil {
		return nil, err
	}

	telemetry.ObserveMarkers("s3", func(report func(string, int)) {
		for name, b := range f.buckets {
			report(name, b.markers.count())
		}
	})

	return f, nil
}

// start makes the buckets, waiting for versitygw to come up, and reads the
// markers.
func (f *Fork) start(ctx context.Context) error {
	deadline := time.Now().Add(time.Minute)

	for {
		err := f.hidden.create(ctx)
		if err == nil {
			break
		}

		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("versitygw: %w", err)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-time.After(500 * time.Millisecond):
		}
	}

	for name, b := range f.buckets {
		if err := b.upper.create(ctx); err != nil {
			return err
		}

		if len(f.CORS) > 0 {
			if err := b.upper.setCORS(ctx, f.CORS); err != nil {
				return err
			}
		}

		var err error

		b.markers, err = loadMarkers(ctx, f.hidden, name)
		if err != nil {
			return fmt.Errorf("delete markers of %s: %w", name, err)
		}

		f.Log.Info("blobfork: ready", "bucket", name, "deleted", b.markers.count(), "cors", strings.Join(f.CORS, ","))
	}

	return nil
}

// create makes the bucket, unless it's there.
func (b *Bucket) create(ctx context.Context) error {
	res, err := b.Do(ctx, http.MethodPut, "", nil, nil, nil, 0)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	code := errorCode(body)
	if res.StatusCode == http.StatusOK || code == "BucketAlreadyOwnedByYou" || code == "BucketAlreadyExists" {
		return nil
	}

	return fmt.Errorf("create bucket %s: %s %s", b.Name, res.Status, code)
}

// What blobfork steps in for.
const (
	routePass = iota
	routeRead
	routeDelete
	routeDeleteMany
	routeList
	routeListBuckets
)

type route struct {
	kind int
	b    *forked
	key  string

	// v1 is a ListObjects of the first version (marker, not start-after).
	v1 bool

	// keys are a DeleteObjects' keys.
	keys []string
}

type routeKey struct{}

// readQuery is what a read may have in its query and still be a plain read
// of the object: the response overrides, the part, and the signature.
func readQuery(key string) bool {
	return strings.HasPrefix(key, "response-") || strings.HasPrefix(strings.ToLower(key), "x-amz-") || key == "partNumber" || key == "x-id"
}

// listQueryV1 is what ListObjects (the first version) has in its query.
var listQueryV1 = map[string]bool{"prefix": true, "delimiter": true, "marker": true, "max-keys": true, "encoding-type": true}

// writesInPlace are the subresources whose writes change an object that's
// there: an object only in the lower layer is copied up first.
var writesInPlace = []string{"tagging", "acl", "retention", "legal-hold"}

func (f *Fork) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == HealthPath {
		f.health(w, r)

		return
	}

	// SigV4 signs the host the app sent to. Behind a proxy that passes on a
	// host of its own, that's X-Forwarded-Host; the first, if several
	// proxies added one. versitygw then checks against it, presigned URLs too.
	if forwarded := r.Header.Get("X-Forwarded-Host"); f.TrustForwardedHost && forwarded != "" {
		host, _, _ := strings.Cut(forwarded, ",")
		r.Host = strings.TrimSpace(host)
	}

	// blobfork takes only signed requests, as a request versitygw answers is
	// one the app may read through: an unsigned one would be anonymous, which
	// a bucket policy in the fork could let in. A browser's preflight and a
	// form upload (which signs its policy) pass.
	if !signed(r) && r.Method != http.MethodOptions && !formUpload(r) {
		f.refuse(w, http.StatusForbidden, "AccessDenied", "blobfork takes requests signed with SigV4.")

		return
	}

	rt := f.route(r)

	name := ""
	if rt.b != nil {
		name = rt.b.name
	}

	r = r.WithContext(telemetry.Name(r.Context(), "s3", spanName(r, rt), name))
	telemetry.Answered(r.Context(), telemetry.AnsweredByFork)

	status := &telemetry.StatusWriter{ResponseWriter: w}
	w = status

	defer func() { telemetry.Finish(r.Context(), status.Status) }()

	if rt.kind == routeDeleteMany {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		r.Body.Close()

		if err != nil {
			f.fail(w, r, err)

			return
		}

		var request struct {
			Objects []struct {
				Key string `xml:"Key"`
			} `xml:"Object"`
		}

		xml.Unmarshal(body, &request)

		for _, object := range request.Objects {
			rt.keys = append(rt.keys, object.Key)
		}

		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}

	if r.Method == http.MethodPut && rt.key != "" {
		if err := f.copyUpFor(r, rt); err != nil {
			f.fail(w, r, err)

			return
		}
	}

	if rt.kind != routePass {
		r = r.WithContext(context.WithValue(r.Context(), routeKey{}, rt))
	}

	f.proxy.ServeHTTP(w, r)
}

func signed(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") || r.URL.Query().Get("X-Amz-Signature") != ""
}

func formUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data")
}

// route says what a request is, for a forked bucket (path style); anything
// else passes.
func (f *Fork) route(r *http.Request) route {
	query := r.URL.Query()

	if r.URL.Path == "/" || r.URL.Path == "" {
		if r.Method == http.MethodGet && !query.Has("list-type") {
			return route{kind: routeListBuckets}
		}

		return route{}
	}

	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")

	b, ok := f.buckets[bucket]
	if !ok {
		return route{}
	}

	if key == "" {
		switch {
		case r.Method == http.MethodGet && query.Get("list-type") == "2":
			return route{kind: routeList, b: b}

		case r.Method == http.MethodGet && onlyQuery(query, func(k string) bool { return listQueryV1[k] || readQuery(k) }):
			return route{kind: routeList, b: b, v1: true}

		case r.Method == http.MethodPost && query.Has("delete"):
			return route{kind: routeDeleteMany, b: b}
		}

		return route{}
	}

	rt := route{b: b, key: key}

	switch {
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && onlyQuery(query, readQuery):
		rt.kind = routeRead

	case r.Method == http.MethodDelete && onlyQuery(query, readQuery):
		rt.kind = routeDelete
	}

	return rt
}

func onlyQuery(query url.Values, allowed func(string) bool) bool {
	for key := range query {
		if !allowed(key) {
			return false
		}
	}

	return true
}

// health answers HealthPath: versitygw answers for the hidden bucket.
func (f *Fork) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	res, err := f.hidden.Do(ctx, http.MethodHead, "", nil, nil, nil, 0)
	if err != nil {
		http.Error(w, "versitygw: "+err.Error(), http.StatusServiceUnavailable)

		return
	}

	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		http.Error(w, "versitygw: "+res.Status, http.StatusServiceUnavailable)

		return
	}

	io.WriteString(w, "ok\n")
}

// spanName is what blobfork does with a request, for its span.
func spanName(r *http.Request, rt route) string {
	switch rt.kind {
	case routeRead:
		return "read"

	case routeDelete, routeDeleteMany:
		return "delete"

	case routeList:
		return "list"

	case routeListBuckets:
		return "list buckets"
	}

	if r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "" {
		return "copy"
	}

	return "pass " + r.Method
}

// copyUpFor copies a lower object up before a write that needs it in the
// fork: the source of a copy, or the object a write changes in place.
func (f *Fork) copyUpFor(r *http.Request, rt route) error {
	if source := r.Header.Get("X-Amz-Copy-Source"); source != "" {
		b, key, ok := f.sourceKey(source)
		if !ok {
			return nil
		}

		return f.copyUp(r.Context(), b, key)
	}

	query := r.URL.Query()

	for _, sub := range writesInPlace {
		if query.Has(sub) {
			return f.copyUp(r.Context(), rt.b, rt.key)
		}
	}

	return nil
}

// sourceKey is the object x-amz-copy-source names, if it's in a forked
// bucket and not a version of it: "/<bucket>/<key>" or "<bucket>/<key>",
// URL-encoded.
func (f *Fork) sourceKey(source string) (*forked, string, bool) {
	path, version, _ := strings.Cut(source, "?")
	if version != "" {
		return nil, "", false
	}

	decoded, err := url.PathUnescape(path)
	if err != nil {
		return nil, "", false
	}

	bucket, key, _ := strings.Cut(strings.TrimPrefix(decoded, "/"), "/")

	b, ok := f.buckets[bucket]

	return b, key, ok && key != ""
}

// modify steps in on versitygw's answer, where the lower layer has a say.
func (f *Fork) modify(res *http.Response) error {
	rt, ok := res.Request.Context().Value(routeKey{}).(route)
	if !ok {
		return nil
	}

	switch rt.kind {
	case routeRead:
		return f.read(res, rt)

	case routeDelete:
		return f.delete(res, rt)

	case routeDeleteMany:
		return f.deleteMany(res, rt)

	case routeList:
		return f.list(res, rt)

	case routeListBuckets:
		return f.listBuckets(res)
	}

	return nil
}

// read answers a read the fork can't from the lower layer, unless a marker
// hides it. versitygw checks the signature first, so a 404 means the app may
// read.
func (f *Fork) read(res *http.Response, rt route) error {
	if res.StatusCode != http.StatusNotFound || rt.b.markers.has(rt.key) {
		return nil
	}

	req := res.Request

	// A HEAD's 404 has no body to say why; the bucket is there, so it's
	// the key.
	if req.Method == http.MethodGet {
		body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		res.Body.Close()

		if err != nil {
			return err
		}

		if errorCode(body) != "NoSuchKey" {
			res.Body = io.NopCloser(bytes.NewReader(body))

			return nil
		}
	}

	query := url.Values{}

	for key, values := range req.URL.Query() {
		if strings.HasPrefix(key, "response-") || key == "partNumber" {
			query[key] = values
		}
	}

	lower, err := rt.b.lower.Object(req.Context(), req.Method, rt.key, query, req.Header)
	if err != nil {
		return err
	}

	res.Body.Close()
	replace(res, lower)

	telemetry.Answered(req.Context(), telemetry.AnsweredByLower)
	telemetry.LowerReads.Add(req.Context(), 1, telemetry.Attrs("s3", rt.b.name))

	return nil
}

// delete leaves a marker where the lower layer has the object, so it stays
// deleted. versitygw answers 204 either way, as S3 does.
func (f *Fork) delete(res *http.Response, rt route) error {
	if res.StatusCode/100 != 2 {
		return nil
	}

	return rt.b.hide(res.Request.Context(), rt.key)
}

// deleteMany leaves markers for the keys of a DeleteObjects that versitygw
// deleted, or had nothing to delete for.
func (f *Fork) deleteMany(res *http.Response, rt route) error {
	if res.StatusCode != http.StatusOK {
		return nil
	}

	body, err := io.ReadAll(res.Body)
	res.Body.Close()

	if err != nil {
		return err
	}

	res.Body = io.NopCloser(bytes.NewReader(body))

	var result struct {
		Errors []struct {
			Key string `xml:"Key"`
		} `xml:"Error"`
	}

	xml.Unmarshal(body, &result)

	failed := map[string]bool{}
	for _, e := range result.Errors {
		failed[e.Key] = true
	}

	ctx := res.Request.Context()

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
		slots = make(chan struct{}, 16)
	)

	for _, key := range rt.keys {
		if failed[key] {
			continue
		}

		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()

			if err := rt.b.hide(ctx, key); err != nil {
				mu.Lock()
				first = cmpOr(first, err)
				mu.Unlock()
			}
		})
	}

	wg.Wait()

	return first
}

// hide leaves a marker for a key the lower layer has.
func (b *forked) hide(ctx context.Context, key string) error {
	if b.markers.has(key) {
		return nil
	}

	below, err := b.inLower(ctx, key)
	if err != nil || !below {
		return err
	}

	return b.markers.add(ctx, key)
}

// list answers ListObjects with both layers merged, once versitygw has said the
// app may list.
func (f *Fork) list(res *http.Response, rt route) error {
	if res.StatusCode != http.StatusOK {
		return nil
	}

	io.Copy(io.Discard, res.Body)
	res.Body.Close()

	req := res.Request
	query := req.URL.Query()

	max := 1000
	if raw := query.Get("max-keys"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err == nil && n >= 0 && n < max {
			max = n
		}
	}

	m := &merge{
		b:          rt.b,
		v1:         rt.v1,
		prefix:     query.Get("prefix"),
		delimiter:  query.Get("delimiter"),
		encoding:   query.Get("encoding-type"),
		fetchOwner: rt.v1 || query.Get("fetch-owner") == "true",
		attributes: req.Header.Get("X-Amz-Optional-Object-Attributes"),
		max:        max,
	}

	telemetry.Answered(req.Context(), telemetry.AnsweredByMerge)
	telemetry.MergedPages.Add(req.Context(), 1, telemetry.Attrs("s3", rt.b.name))

	body, err := m.answer(req.Context(), query)
	if errors.Is(err, errBadToken) {
		answer(res, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")

		return nil
	}

	if err != nil {
		return err
	}

	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))
	res.Header.Set("Content-Length", strconv.Itoa(len(body)))
	res.Header.Set("Content-Type", "application/xml")

	return nil
}

// listBuckets leaves the hidden bucket out of ListBuckets.
func (f *Fork) listBuckets(res *http.Response) error {
	if res.StatusCode != http.StatusOK {
		return nil
	}

	body, err := io.ReadAll(res.Body)
	res.Body.Close()

	if err != nil {
		return err
	}

	body = withoutBucket(body, HiddenBucket)

	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))
	res.Header.Set("Content-Length", strconv.Itoa(len(body)))

	return nil
}

// withoutBucket leaves the <Bucket> element named name out of a ListBuckets
// answer, whatever the order of its elements and the space between them: a
// bucket's name has nothing XML escapes, so its <Name> is the name as it is.
func withoutBucket(body []byte, name string) []byte {
	open, end := []byte("<Bucket>"), []byte("</Bucket>")
	want := []byte("<Name>" + name + "</Name>")

	for from := 0; ; {
		start := bytes.Index(body[from:], open)
		if start < 0 {
			return body
		}

		start += from

		length := bytes.Index(body[start:], end)
		if length < 0 {
			return body
		}

		stop := start + length + len(end)

		if bytes.Contains(body[start:stop], want) {
			return append(body[:start:start], body[stop:]...)
		}

		from = stop
	}
}

// inLower says whether the lower layer has an object.
func (b *forked) inLower(ctx context.Context, key string) (bool, error) {
	res, err := b.lower.Object(ctx, http.MethodHead, key, nil, http.Header{})
	if err != nil {
		return false, err
	}

	res.Body.Close()

	switch res.StatusCode {
	case http.StatusOK:
		return true, nil

	case http.StatusNotFound:
		return false, nil
	}

	return false, fmt.Errorf("lower layer: %s", res.Status)
}

// fail answers an error of blobfork's own as S3 would, 500 InternalError.
func (f *Fork) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}

	f.Log.Error("blobfork: request failed", "method", r.Method, "path", r.URL.Path, "err", err)

	f.refuse(w, http.StatusInternalServerError, "InternalError", "blobfork: "+err.Error())
}

func (f *Fork) refuse(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	w.Write(errorBody(code, message))
}

// replace makes res the lower layer's answer.
func replace(res, lower *http.Response) {
	header := lower.Header.Clone()

	for _, hop := range []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade"} {
		header.Del(hop)
	}

	res.StatusCode = lower.StatusCode
	res.Status = lower.Status
	res.Header = header
	res.Body = lower.Body
	res.ContentLength = lower.ContentLength
}

// answer makes res an error of blobfork's own, in S3's shape.
func answer(res *http.Response, status int, code, message string) {
	body := errorBody(code, message)

	res.StatusCode = status
	res.Status = fmt.Sprintf("%d %s", status, http.StatusText(status))
	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))

	res.Header.Set("Content-Type", "application/xml")
	res.Header.Set("Content-Length", strconv.Itoa(len(body)))
}

func errorBody(code, message string) []byte {
	var b bytes.Buffer

	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>`)
	xml.EscapeText(&b, []byte(code))
	b.WriteString("</Code><Message>")
	xml.EscapeText(&b, []byte(message))
	b.WriteString("</Message></Error>")

	return b.Bytes()
}

func cmpOr(a, b error) error {
	if a != nil {
		return a
	}

	return b
}
