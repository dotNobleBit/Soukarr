package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

func inspectFile(ctx context.Context, out io.Writer, filename, storeURL string) (resultErr error) {
	info, err := os.Stat(filename)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("inspection requires a readable regular file")
	}
	file, err := os.Open(filename)
	if err != nil {
		return errors.New("could not open archive for inspection")
	}
	defer file.Close()
	artifact, err := xpi.Validate(ctx, file)
	if err != nil {
		return fmt.Errorf("inspection failed: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, artifact.Close()) }()

	for _, pkg := range artifact.Packages() {
		m := pkg.Metadata()
		icon := "unavailable"
		if image := pkg.Icon(); image != nil {
			icon = fmt.Sprintf("PNG (%d×%d)", image.Width(), image.Height())
		}
		if _, err := fmt.Fprintf(out, "id=%s name=%s version=%s manifest_version=%d\n"+
			"  description=%s author=%s default_locale=%s\n"+
			"  gecko_min=%s gecko_max=%s android_min=%s android_max=%s\n"+
			"  size_bytes=%d sha256=%s icon=%s\n"+
			"  Update URL: %s.\n",
			inspectionText(m.ID), inspectionText(m.Name), inspectionText(m.Version), m.ManifestVersion,
			inspectionText(m.Description), inspectionText(m.Author), inspectionText(m.DefaultLocale),
			inspectionText(m.Gecko.StrictMinVersion), inspectionText(m.Gecko.StrictMaxVersion),
			inspectionText(m.Android.StrictMinVersion), inspectionText(m.Android.StrictMaxVersion),
			pkg.Size(), pkg.SHA256(), icon, updateCompatibility(m.UpdateURL, storeURL)); err != nil {
			return err
		}
		if warning := pkg.CompatibilityWarning(); warning != "" {
			if _, err := fmt.Fprintln(out, "  Warning:", warning); err != nil {
				return err
			}
		}
	}
	_, err = fmt.Fprintf(out, "Structurally validated %d extension package(s). Signature and publisher authenticity were not verified.\n", len(artifact.Packages()))
	return err
}

func inspectionText(value string) string {
	// The same terminal escaping and URL redaction used for provider metadata.
	return artifactText(value, config.Source{})
}

// Read only the optional store setting so local inspection does not depend on
// source configuration or instantiate a provider.
func inspectionStoreURL() string {
	var entries []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "STORE_URL") {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return ""
	}
	cfg, err := config.Parse(entries)
	if err != nil {
		return ""
	}
	return cfg.StoreURL
}

func updateCompatibility(updateURL, storeURL string) string {
	if updateURL == "" {
		return "not declared"
	}
	store, storeErr := url.Parse(storeURL)
	update, updateErr := url.Parse(updateURL)
	if storeErr != nil || store.Host == "" || updateErr != nil {
		return "compatibility unknown without a valid STORE_URL"
	}
	port := func(u *url.URL) int {
		if u.Port() == "" {
			return 443
		}
		number, _ := strconv.Atoi(u.Port())
		return number
	}
	if store.Scheme != update.Scheme || !strings.EqualFold(store.Hostname(), update.Hostname()) || port(store) != port(update) {
		return "different origin from STORE_URL"
	}
	base := path.Join("/", store.Path, "updates") + "/"
	if !strings.HasPrefix(path.Clean(update.Path), base) {
		return "matches the STORE_URL origin, outside its /updates/ path"
	}
	return "matches the STORE_URL origin and /updates/ path"
}
