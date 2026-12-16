package azure

import (
	"net/http"
	"testing"
)

// A browser's preflight for an upload straight to the fork passes: blobfork
// gives the account a CORS rule as it starts, which Azurite has none of.
func TestCORSPreflight(t *testing.T) {
	e := setup(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, e.proxy.URL+"/blobfork/"+e.name+"/upload.png", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Origin", "https://app--pr-1.example.com")
	req.Header.Set("Access-Control-Request-Method", http.MethodPut)
	req.Header.Set("Access-Control-Request-Headers", "x-ms-blob-type,content-type")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("preflight: %d %s", res.StatusCode, res.Header.Get("X-Ms-Error-Code"))
	}

	if origin := res.Header.Get("Access-Control-Allow-Origin"); origin == "" {
		t.Fatalf("preflight: no Access-Control-Allow-Origin")
	}
}

func TestCORSOrigins(t *testing.T) {
	for value, want := range map[string]string{
		"":                                      "*",
		"*":                                     "*",
		"off":                                   CORSOff,
		"https://a.example.com, https://b.test": "https://a.example.com,https://b.test",
	} {
		got, err := CORSOrigins(value)
		if err != nil || got != want {
			t.Errorf("CORSOrigins(%q) = %q, %v; want %q", value, got, err, want)
		}
	}

	if _, err := CORSOrigins("example.com"); err == nil {
		t.Error("CORSOrigins(example.com): no error")
	}
}
