package azure

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

// PublicAccess is who may read a container without a key: nobody (""), anyone
// a blob they name ("blob"), or anyone the whole container, listings too
// ("container"). As x-ms-blob-public-access has it.
type PublicAccess string

const (
	AccessPrivate   PublicAccess = ""
	AccessBlob      PublicAccess = "blob"
	AccessContainer PublicAccess = "container"
)

// publicAccessor is a lower layer that can say what anyone may read of it.
// The fork's container gets the same, so an app's unsigned URLs to a public
// container (its images, say) work against the fork as they do against the
// real one.
type publicAccessor interface {
	PublicAccess(ctx context.Context) (PublicAccess, error)
}

// probeBlob is a blob no container has, asked for to tell "blob" from private.
const probeBlob = "blobfork-public-access-probe"

// PublicAccess asks the real container what anyone may read, as anyone does,
// without the SAS: Get Container Properties, which tells it, needs the
// account's key. A listing that answers is "container"; a missing blob that's
// a 404 BlobNotFound, not a refusal, is "blob".
func (l *SASLayer) PublicAccess(ctx context.Context) (PublicAccess, error) {
	status, code, err := l.anonymous(ctx, http.MethodGet, l.URL+"?restype=container&comp=list&maxresults=1")
	if err != nil {
		return AccessPrivate, err
	}

	if status == http.StatusOK {
		return AccessContainer, nil
	}

	status, code, err = l.anonymous(ctx, http.MethodHead, l.URL+"/"+probeBlob)
	if err != nil {
		return AccessPrivate, err
	}

	if status == http.StatusNotFound && code == string(bloberror.BlobNotFound) {
		return AccessBlob, nil
	}

	return AccessPrivate, nil
}

// anonymous sends a request without the SAS: its status and error code.
func (l *SASLayer) anonymous(ctx context.Context, method, target string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, "", err
	}

	res, err := l.Client.Do(req)
	if err != nil {
		return 0, "", err
	}

	res.Body.Close()

	return res.StatusCode, res.Header.Get("X-Ms-Error-Code"), nil
}

// matchAccess gives the fork's container the real one's public access, when
// it differs, keeping the stored access policies the app may have set.
func (c *forked) matchAccess(ctx context.Context, want PublicAccess) error {
	policy, err := c.client.GetAccessPolicy(ctx, nil)
	if err != nil {
		return err
	}

	have := AccessPrivate
	if policy.BlobPublicAccess != nil {
		have = PublicAccess(*policy.BlobPublicAccess)
	}

	if have == want {
		return nil
	}

	options := &container.SetAccessPolicyOptions{ContainerACL: policy.SignedIdentifiers}

	if want != AccessPrivate {
		access := container.PublicAccessType(want)
		options.Access = &access
	}

	if _, err := c.client.SetAccessPolicy(ctx, options); err != nil {
		return fmt.Errorf("public access %q: %w", want, err)
	}

	return nil
}
