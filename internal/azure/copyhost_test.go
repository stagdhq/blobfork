package azure

import (
	"net/url"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
)

// A copy whose source is a SAS URL on the fork's public host, which Azurite
// can't reach (the app's endpoint is a preview's ingress), as Vault's
// copyObject sends it: one blob the app wrote, one only in the real
// container.
func TestCopyFromPublicHost(t *testing.T) {
	e := setup(t)
	e.seed(t, map[string]string{"lab.txt": "lab's"})
	e.write(t, "own.txt", "the fork's")

	ctx := t.Context()

	for name, want := range map[string]string{"own.txt": "the fork's", "lab.txt": "lab's"} {
		source, err := e.app.NewBlobClient(name).GetSASURL(sas.BlobPermissions{Read: true}, time.Now().Add(time.Hour), nil)
		if err != nil {
			t.Fatal(err)
		}

		u, _ := url.Parse(source)
		u.Scheme, u.Host = "https", "blob--pr-1.example.invalid"

		dest := e.app.NewBlobClient("copy-of-" + name)

		res, err := dest.StartCopyFromURL(ctx, u.String(), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		for status := *res.CopyStatus; status == blob.CopyStatusTypePending; {
			time.Sleep(100 * time.Millisecond)

			props, err := dest.GetProperties(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}

			status = *props.CopyStatus
		}

		if body, err := e.read(t, "copy-of-"+name); err != nil || body != want {
			t.Fatalf("%s: %q %v", name, body, err)
		}
	}
}

// A copy signed with the wrong key is refused, not signed again by blobfork.
func TestCopyWithWrongKeyRefused(t *testing.T) {
	e := setup(t)
	e.write(t, "own.txt", "the fork's")

	ctx := t.Context()

	source, err := e.app.NewBlobClient("own.txt").GetSASURL(sas.BlobPermissions{Read: true}, time.Now().Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}

	wrongCred, _ := container.NewSharedKeyCredential("blobfork", labKey)

	wrong, err := container.NewClientWithSharedKeyCredential(e.proxy.URL+"/blobfork/"+e.name, wrongCred, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = wrong.NewBlobClient("stolen.txt").StartCopyFromURL(ctx, source, nil)
	if !bloberror.HasCode(err, bloberror.AuthorizationFailure, bloberror.AuthenticationFailed) {
		t.Fatalf("copy with the wrong key: %v", err)
	}

	if _, err := e.read(t, "stolen.txt"); err == nil {
		t.Fatal("copy with the wrong key was made")
	}
}
