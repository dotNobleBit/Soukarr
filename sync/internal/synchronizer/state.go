package synchronizer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/publisher"
)

type processedArtifact struct {
	MetadataHash string
	Packages     []publisher.Result
}

func sourceKey(source config.Source) string {
	return fingerprint(strings.ToLower(source.Name), string(source.Type), string(source.Mode),
		endpointIdentity(source.URL), endpointIdentity(source.APIURL), source.Branch)
}

func endpointIdentity(value string) string {
	endpoint, err := url.Parse(value)
	if err != nil {
		return ""
	}
	endpoint.User = nil
	endpoint.Host = strings.ToLower(endpoint.Host)
	endpoint.RawQuery, endpoint.Fragment, endpoint.RawFragment, endpoint.ForceQuery = "", "", "", false
	return endpoint.String()
}

func metadataKey(artifact providers.Artifact) string {
	size := ""
	if artifact.Size != nil {
		size = strconv.FormatInt(*artifact.Size, 10)
	}
	return fingerprint(artifact.Name, artifact.Version, size, strings.ToLower(artifact.SHA256),
		artifact.CreatedAt.UTC().Format(time.RFC3339Nano))
}

func fingerprint(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
