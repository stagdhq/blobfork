package azure

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Azure answers anonymous requests without x-ms-error-code (a HEAD without a
// body at all), unlike Azurite: the probes read the code from a GET's body.
func TestPublicAccessAsAzureAnswers(t *testing.T) {
	cases := map[string]struct {
		list, blob string
		want       PublicAccess
	}{
		"blob":      {list: "ResourceNotFound", blob: "BlobNotFound", want: AccessBlob},
		"private":   {list: "ResourceNotFound", blob: "ResourceNotFound", want: AccessPrivate},
		"container": {want: AccessContainer},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("sig") != "" {
					t.Errorf("the probe sent the SAS: %s", r.URL)
				}

				code := c.blob
				if r.URL.Query().Get("comp") == "list" {
					code = c.list
				}

				if code == "" {
					w.Write([]byte("<EnumerationResults/>"))

					return
				}

				w.WriteHeader(http.StatusNotFound)

				if r.Method != http.MethodHead {
					w.Write([]byte("\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"utf-8\"?><Error><Code>" + code + "</Code><Message>…</Message></Error>"))
				}
			}))
			t.Cleanup(azure.Close)

			layer, err := NewSASLayer(azure.URL + "/files?sv=2021-08-06&sp=rl&sig=x")
			if err != nil {
				t.Fatal(err)
			}

			got, err := layer.PublicAccess(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}
