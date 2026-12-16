package azure

import (
	"context"
	"fmt"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
)

// corsMethods are the methods a browser may send: every one the blob API
// takes.
const corsMethods = "DELETE,GET,HEAD,MERGE,OPTIONS,POST,PATCH,PUT"

// corsMaxAge is how long a browser may keep a preflight's answer, in
// seconds.
const corsMaxAge = 3600

// setCORS gives the account one CORS rule, for the origins given, so a
// browser can upload and download straight to the fork with a SAS, as it
// does to a real account with rules set in the portal. Azurite starts with
// none and refuses every preflight (CorsPreflightFailure). The fork's other
// service properties are left as they are, and an app that sets rules of its
// own after blobfork starts keeps them until blobfork starts again.
func setCORS(ctx context.Context, client *service.Client, origins []string) error {
	_, err := client.SetProperties(ctx, &service.SetPropertiesOptions{
		CORS: []*service.CORSRule{{
			AllowedOrigins:  to.Ptr(strings.Join(origins, ",")),
			AllowedMethods:  to.Ptr(corsMethods),
			AllowedHeaders:  to.Ptr("*"),
			ExposedHeaders:  to.Ptr("*"),
			MaxAgeInSeconds: to.Ptr[int32](corsMaxAge),
		}},
	})
	if err != nil {
		return fmt.Errorf("CORS rules for %v: %w", origins, err)
	}

	return nil
}
