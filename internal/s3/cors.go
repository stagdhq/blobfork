package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// corsMethods are the methods a browser may send: every one S3 allows in a
// CORS rule.
var corsMethods = []string{"GET", "PUT", "POST", "DELETE", "HEAD"}

// corsMaxAge is how long a browser may keep a preflight's answer, in
// seconds.
const corsMaxAge = 3600

type corsConfiguration struct {
	XMLName xml.Name   `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CORSConfiguration"`
	Rules   []corsRule `xml:"CORSRule"`
}

type corsRule struct {
	AllowedOrigins []string `xml:"AllowedOrigin"`
	AllowedMethods []string `xml:"AllowedMethod"`
	AllowedHeaders []string `xml:"AllowedHeader"`
	ExposeHeaders  []string `xml:"ExposeHeader"`
	MaxAgeSeconds  int      `xml:"MaxAgeSeconds"`
}

// setCORS gives the fork's bucket one CORS rule, for the origins given, so a
// browser can upload and download straight to the fork with a presigned URL,
// as it does to a real bucket with CORS rules. versitygw's buckets start
// with none, and the real bucket's can't be read with a key that only reads
// and lists. An app that sets rules of its own after blobfork starts keeps
// them until blobfork starts again.
func (b *Bucket) setCORS(ctx context.Context, origins []string) error {
	body, err := xml.Marshal(corsConfiguration{Rules: []corsRule{{
		AllowedOrigins: origins,
		AllowedMethods: corsMethods,
		AllowedHeaders: []string{"*"},
		ExposeHeaders:  []string{"ETag", "x-amz-version-id", "x-amz-request-id"},
		MaxAgeSeconds:  corsMaxAge,
	}}})
	if err != nil {
		return err
	}

	sum := md5.Sum(body)

	header := http.Header{}
	header.Set("Content-Type", "application/xml")
	header.Set("Content-Md5", base64.StdEncoding.EncodeToString(sum[:]))

	res, err := b.Do(ctx, http.MethodPut, "", url.Values{"cors": {""}}, header, bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return fmt.Errorf("CORS rules of %s: %w", b.Name, err)
	}
	defer res.Body.Close()

	if res.StatusCode/100 != 2 {
		answer, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))

		return fmt.Errorf("CORS rules of %s: %s %s", b.Name, res.Status, errorCode(answer))
	}

	return nil
}
