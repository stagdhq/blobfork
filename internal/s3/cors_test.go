package s3

import (
	"net/http"
	"testing"
)

// A browser's preflight for an upload straight to the fork passes without
// the app setting CORS rules: blobfork gives the bucket one as it starts,
// which versitygw's buckets have none of.
func TestCORSPreflight(t *testing.T) {
	e := setup(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, e.proxy.URL+"/"+e.bucket+"/upload.png", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Origin", "https://app--pr-1.example.com")
	req.Header.Set("Access-Control-Request-Method", http.MethodPut)
	req.Header.Set("Access-Control-Request-Headers", "content-type")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("preflight: %d", res.StatusCode)
	}

	if origin := res.Header.Get("Access-Control-Allow-Origin"); origin == "" {
		t.Fatalf("preflight: no Access-Control-Allow-Origin")
	}
}
