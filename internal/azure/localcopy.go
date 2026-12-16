package azure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// localCopy points a copy whose source is in the app's account at Azurite
// itself. The app names the source at its own endpoint, which in a preview
// is a public address: Azurite checks a source with a SAS by asking for it
// at that address, after making sure it's the request's own host, and a
// preview's edge changes the host, so it answered CannotVerifyCopySource.
// The copy itself Azurite makes from its own store, by account, container
// and blob.
//
// x-ms-copy-source is signed with Shared Key, so a request signed with it is
// signed again with the account's key, and only if the app's signature is
// good: blobfork never signs what Azurite would have refused. One it can't
// check passes as it came. A SAS doesn't sign headers.
func (f *Fork) localCopy(out *http.Request, azurite *url.URL) {
	source := out.Header.Get("X-Ms-Copy-Source")
	if source == "" {
		return
	}

	local, ok := f.localSource(azurite, source)
	if !ok {
		return
	}

	auth := out.Header.Get("Authorization")
	signed := auth != ""

	if signed && !hmac.Equal([]byte(auth), []byte(f.sharedKey(out))) {
		return
	}

	out.Header.Set("X-Ms-Copy-Source", local)
	out.Host = azurite.Host

	if signed {
		out.Header.Set("Authorization", f.sharedKey(out))
	}
}

// localSource is a copy source in the app's account as Azurite reaches it,
// path style at its own address. ok is false for any other source.
func (f *Fork) localSource(azurite *url.URL, source string) (string, bool) {
	u, err := url.Parse(source)
	if err != nil {
		return "", false
	}

	path := strings.TrimPrefix(u.EscapedPath(), "/")

	switch {
	case strings.HasPrefix(path, f.Account+"/"):

	case strings.HasPrefix(u.Hostname(), f.Account+"."):
		path = f.Account + "/" + path

	default:
		return "", false
	}

	return azurite.Scheme + "://" + azurite.Host + "/" + path + query(u), true
}

func query(u *url.URL) string {
	if u.RawQuery == "" {
		return ""
	}

	return "?" + u.RawQuery
}

// sharedKey is the request's Authorization with the account's key, as
// Shared Key signs it for the blob service.
// https://learn.microsoft.com/rest/api/storageservices/authorize-with-shared-key
func (f *Fork) sharedKey(r *http.Request) string {
	key, err := base64.StdEncoding.DecodeString(f.Key)
	if err != nil {
		return ""
	}

	length := r.Header.Get("Content-Length")
	if r.ContentLength > 0 {
		length = strconv.FormatInt(r.ContentLength, 10)
	}

	if length == "0" {
		length = ""
	}

	h := r.Header

	date := h.Get("Date")
	if h.Get("X-Ms-Date") != "" {
		date = ""
	}

	toSign := strings.Join([]string{
		r.Method,
		h.Get("Content-Encoding"),
		h.Get("Content-Language"),
		length,
		h.Get("Content-Md5"),
		h.Get("Content-Type"),
		date,
		h.Get("If-Modified-Since"),
		h.Get("If-Match"),
		h.Get("If-None-Match"),
		h.Get("If-Unmodified-Since"),
		h.Get("Range"),
		canonicalHeaders(h),
		f.canonicalResource(r.URL),
	}, "\n")

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(toSign))

	return "SharedKey " + f.Account + ":" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// canonicalHeaders are the x-ms- headers, by name.
func canonicalHeaders(h http.Header) string {
	values := map[string]string{}

	for name, v := range h {
		name = strings.ToLower(strings.TrimSpace(name))

		if strings.HasPrefix(name, "x-ms-") {
			values[name] = strings.Join(v, ",")
		}
	}

	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}

	sort.Strings(names)

	lines := make([]string, len(names))
	for i, name := range names {
		lines[i] = name + ":" + values[name]
	}

	return strings.Join(lines, "\n")
}

// canonicalResource is the account, the path as sent, and the query by
// name.
func (f *Fork) canonicalResource(u *url.URL) string {
	resource := "/" + f.Account + u.EscapedPath()
	if u.Path == "" {
		resource += "/"
	}

	params, _ := url.ParseQuery(u.RawQuery)

	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}

	sort.Strings(names)

	for _, name := range names {
		values := params[name]
		sort.Strings(values)

		resource += "\n" + strings.ToLower(name) + ":" + strings.Join(values, ",")
	}

	return resource
}
