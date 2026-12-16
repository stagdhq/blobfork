package azure

import (
	"context"
	"fmt"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
)

// CORSOff leaves the account's CORS rules as they are.
const CORSOff = "off"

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
func setCORS(ctx context.Context, client *service.Client, origins string) error {
	_, err := client.SetProperties(ctx, &service.SetPropertiesOptions{
		CORS: []*service.CORSRule{{
			AllowedOrigins:  to.Ptr(origins),
			AllowedMethods:  to.Ptr(corsMethods),
			AllowedHeaders:  to.Ptr("*"),
			ExposedHeaders:  to.Ptr("*"),
			MaxAgeInSeconds: to.Ptr[int32](corsMaxAge),
		}},
	})
	if err != nil {
		return fmt.Errorf("CORS rules for %s: %w", origins, err)
	}

	return nil
}

// CORSOrigins reads --cors: "*", origins apart by commas or spaces, or
// "off". Empty is "*".
func CORSOrigins(value string) (string, error) {
	value = strings.TrimSpace(value)

	if value == "" || value == "*" {
		return "*", nil
	}

	if value == CORSOff {
		return CORSOff, nil
	}

	origins := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })

	for _, origin := range origins {
		if origin != "*" && !strings.HasPrefix(origin, "http://") && !strings.HasPrefix(origin, "https://") {
			return "", fmt.Errorf("--cors: %q isn't an origin (https://app.example.com), * or off", origin)
		}
	}

	return strings.Join(origins, ","), nil
}
