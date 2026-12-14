# Soukarr

<img src="www/soukarr.svg" alt="Soukarr logo" width="64" height="64">

Soukarr is a self-hosted marketplace for packages from software releases and
CI artifacts. It validates supported packages, including browser extensions
distributed as XPI or ZIP files, and publishes them unchanged in a searchable
catalogue over HTTPS.

## Supported providers and packages

| Provider | `RELEASE`                                                                                                     | `ARTIFACT`                                                                                                    |
|----------|---------------------------------------------------------------------------------------------------------------|---------------------------------------------------------------------------------------------------------------|
| GitHub   | Assets on published, non-draft, non-prerelease releases                                                       | Named Actions artifacts from successful runs on a configured branch of the repository                         |
| GitLab   | Asset links on published releases, including supported direct links and same-project package or job downloads | Named jobs on successful pipelines for a configured branch. Retried, erased, and expired outputs are filtered |
| HTTP     | Reserved configuration without an implemented provider                                                        | No mode                                                                                                       |

The validator supports direct XPIs, Firefox ZIP builds such as WXT builds, and
one ZIP wrapper containing supported packages. The inner package needs a root
`manifest.json` and Manifest V2 or V3. Arbitrary binaries, Chromium-only packages
with a top-level `key` and no Gecko settings, nested wrappers, and ZIP64 are
outside the supported formats.

## Quick start with Docker

Build the image from the repository root. It includes the Go synchronizer,
Nginx and the static frontend.

```sh
docker build -t soukarr .
```

Keep your existing `.env`, `certs/server.crt` and `certs/server.key`. For a new
installation, copy `.env.example` to `.env`, set `STORE_URL` to the full HTTPS
URL and [register your sources](#registering-sources). To create a local CA
and server certificate, pass just the hostname to the script.

```sh
./scripts/generate-certs.sh store.example.org
```

Run the image with the server certificate and key mounted read-only.

```sh
docker run -d --name soukarr --restart unless-stopped \
  --env-file .env -p 127.0.0.1:8443:443 \
  --read-only --shm-size=1g --tmpfs /tmp:rw,nosuid,nodev,noexec,size=1152m \
  --mount "type=bind,src=$PWD/certs/server.crt,dst=/etc/nginx/certs/server.crt,readonly" \
  --mount "type=bind,src=$PWD/certs/server.key,dst=/etc/nginx/certs/server.key,readonly" \
  soukarr
```

Open the URL in `STORE_URL`. The example binds to localhost. Adjust the
binding for remote clients. For a local CA, trust `certs/ca.crt` on clients
and keep `ca.key` offline. Recreate the container after replacing the files.

For a quick local trial, omit both `--mount` lines. Soukarr generates a
self-signed certificate for the hostname or IP in `STORE_URL` on each start.
Browsers will not trust it by default. An incomplete or invalid pair stops
startup.

### Optional Docker Compose

With the same `.env` and both certificate files present, run
`docker compose up -d --build`. When migrating, stop the previous two services
with the old Compose file first to free port 8443. The new service is named
`soukarr`.

### Runtime

A small Go supervisor starts sync and Nginx under separate non-root users.
Nginx starts once sync has published both JSON files. Its environment excludes
repository credentials, and file permissions give it read-only access to the
catalogue and packages. If either process exits, the supervisor stops the
other so Docker can restart the container.

Publication uses the container's memory-backed `/dev/shm`. The example gives
downloads a separate private directory on a second tmpfs. Without the
`/tmp` mount, downloads share the memory budget of `/dev/shm`. Every restart
rebuilds the catalogue from the configured sources.

## Registering sources

A minimal public GitHub release source follows. Replace the fictional URL.

```dotenv
STORE_URL=https://extensions.internal:8443
SOURCES_LIST=tools
SOURCE_tools_TYPE=github
SOURCE_tools_MODE=release
SOURCE_tools_URL=https://github.com/example-org/browser-tools
SOURCE_tools_FILES=*.xpi
```

For multiple independent sources, list each ID once and give it its own prefix.
This example includes a private GitHub release, GitHub Actions, a public
GitLab release, a private GitLab release, and GitLab CI. Use the preceding
single-source example for public GitHub releases.

```dotenv
STORE_URL=https://extensions.internal:8443
SOURCES_LIST=internal,actions,publiclab,privatelab,labci

SOURCE_internal_TYPE=github
SOURCE_internal_MODE=release
SOURCE_internal_URL=https://github.com/example-org/internal-tools
SOURCE_internal_FILES=*.xpi,*-Firefox.zip
SOURCE_internal_TOKEN=REPLACE_WITH_GITHUB_CONTENTS_READ_TOKEN

SOURCE_actions_TYPE=github
SOURCE_actions_MODE=artifact
SOURCE_actions_URL=https://github.com/example-org/preview-tools
SOURCE_actions_BRANCH=Release/Firefox
SOURCE_actions_ARTIFACTS=FirefoxBuild,FirefoxESRBuild
SOURCE_actions_TOKEN=REPLACE_WITH_GITHUB_ACTIONS_READ_TOKEN
SOURCE_actions_INTERVAL=1800
SOURCE_actions_DOWNLOAD_BUTTON_TYPE=download

SOURCE_publiclab_TYPE=gitlab
SOURCE_publiclab_MODE=release
SOURCE_publiclab_URL=https://gitlab.com/example-group/public-tools
SOURCE_publiclab_FILES=*.xpi

SOURCE_privatelab_TYPE=gitlab
SOURCE_privatelab_MODE=release
SOURCE_privatelab_URL=https://gitlab.example.org:8443/example-group/team/internal-tools
SOURCE_privatelab_API_URL=https://gitlab.example.org:8443/api/v4
SOURCE_privatelab_FILES=*-Firefox.zip,*.xpi
SOURCE_privatelab_TOKEN=REPLACE_WITH_GITLAB_READ_API_TOKEN

SOURCE_labci_TYPE=gitlab
SOURCE_labci_MODE=artifact
SOURCE_labci_URL=https://gitlab.com/example-group/preview-tools
SOURCE_labci_ARTIFACTS=build-firefox
SOURCE_labci_BRANCH=main
SOURCE_labci_TOKEN=REPLACE_WITH_GITLAB_READ_API_TOKEN
```

- **Add, disable, remove.** Add the ID to `SOURCES_LIST` and define its fields.
  To disable temporarily set `SOURCE_<id>_ENABLED=false`. To remove it, delete
  both its list entry and its keys. Recreate the container after edits.
- **Select assets.** Release `FILES` entries use case-sensitive Go
  [path globs](https://pkg.go.dev/path#Match). Use `*` for any run of non-slash
  characters, `?` for a single non-slash character, or a class such as `[0-9]`.
  CI `ARTIFACTS` entries use exact case-sensitive names, for Actions artifacts
  on GitHub and jobs on GitLab. CI artifact retention may be shorter than for
  releases.
- **GitHub authentication.** Omit `TOKEN` where anonymous API access is
  available. For private repositories restrict fine-grained tokens to the
  repository and grant **Contents: Read** for release assets or **Actions:
  Read** for Actions. For Enterprise provide the HTTPS API root, usually
  `/api/v3`. [Release assets](https://docs.github.com/en/rest/releases/assets)
  · [Actions artifacts](https://docs.github.com/en/rest/actions/artifacts)
- **GitLab authentication.** Omit `TOKEN` when the relevant API and assets are
  public. For private projects use a personal, group, or project access token
  with `read_api` and a role permitted to read the project, artifacts, or
  package. GitLab visibility and `artifacts:access` can impose stricter limits.
  Deploy or CI job tokens and separately authenticated external release links
  are unsupported. Use an explicit HTTPS `/api/v4` endpoint for self-managed
  GitLab. [Token scopes](https://docs.gitlab.com/security/tokens/access_token_scopes/)
  · [Release links](https://docs.gitlab.com/user/project/releases/release_fields/)
  · [Artifact permissions](https://docs.gitlab.com/ci/yaml/#artifactsaccess)
- **GitLab Generic Package Registry.** A release may link to a same-project
  package download at `/api/v4/projects/<project>/packages/generic/...`.
  Soukarr sends the project's token to that API route. External HTTPS links
  and signed storage handoffs receive no repository token. GitLab's scope
  reference grants package read access with `read_api`. Its generic package
  guide documents `api` for the full package workflow, including uploads.
  Test download access with the read-only scope and the intended project role
  on your instance. [Scope reference](https://docs.gitlab.com/security/tokens/access_token_scopes/)
  · [Generic packages](https://docs.gitlab.com/user/packages/generic_packages/)

Versions come from manifests. The first accepted source owns an identity during
the runtime. Versions compare as up to four numeric components, with missing
trailing components counting as zeros. Different bytes for the highest accepted
equivalent version conflict. Older versions cannot replace it during that
runtime. If only older versions remain, a successful pass hides the item.
Restart resets those protections and rebuilds from current upstream content.

Without a Gecko ID, Soukarr derives an internal ID from the source scope and
normalized asset or wrapper member path. A filename token that matches the
manifest version is normalized. Automatic matches require the same display
name. Use `IDENTITIES` for renames, ambiguous matching, or associating a later
Gecko ID with an existing internal ID. An explicit Gecko ID without that
mapping starts a separate identity. A generated Soukarr ID is not a browser ID.

## Environment variable reference

Application keys, source IDs, modes, provider types, booleans, action keywords,
and theme IDs are case-insensitive. Case-variant duplicate keys and duplicate
source IDs fail validation. URLs, credentials, branch and artifact names, globs,
branding text, and identity selectors retain their case. List entries are
trimmed. Empty entries between commas are invalid. Recreate the container after any
setting change. Restarting a container keeps its original environment.

### General

| Variable | Required | Default | Accepted values and behavior |
| --- | --- | --- | --- |
| `STORE_URL` | Yes | — | Absolute HTTPS URL of the marketplace, including a custom port if used. Credentials, queries and fragments are rejected. Empty is invalid. Local inspection uses it to compare declared update URLs without fetching them. |
| `SYNC_INTERVAL` | No | `3600` | Positive whole seconds, up to 9223372036. An explicit empty value is invalid. |
| `SOURCES_LIST` | No | Empty | Comma-separated ASCII alphanumeric identifiers. Order determines the initial pass order. Omitted or blank means no sources. |

Logs are structured text on stdout, with command errors on stderr. There is no
application log-level or storage-path setting.

### Per-source settings

Use the literal prefix `SOURCE_<id>_` with an ID declared in `SOURCES_LIST`.
A disabled source can omit normally required settings. Supplied fields still
undergo validation. Unknown fields and fields for undeclared IDs are rejected.

| Suffix | Required | Default | Accepted values and behavior |
| --- | --- | --- | --- |
| `TYPE` | Enabled | — | `GITHUB`, `GITLAB`, or reserved `HTTP`. Leave HTTP sources disabled. Empty is invalid when enabled. |
| `MODE` | Enabled GitHub/GitLab | — | `RELEASE` or `ARTIFACT`. Omit for HTTP. Empty is invalid for enabled GitHub/GitLab. |
| `URL` | Enabled | — | HTTPS repository or project URL for GitHub/GitLab, without embedded credentials, query or fragment. Reserved HTTP configurations allow HTTP only without credentials. |
| `API_URL` | Custom GitHub/GitLab hosts | Provider cloud API | HTTPS API base URL. Empty uses the cloud default where supported. Credentials, query and fragment are rejected by these providers. |
| `TOKEN` | Private resources | Empty | Sensitive. API token with repository/project read permissions. Omit or leave empty for anonymous access. |
| `USERNAME` | Only with `PASSWORD` | Empty | Sensitive. Reserved basic-auth value for HTTP configuration. GitHub/GitLab require token auth for private resources. |
| `PASSWORD` | Only with `USERNAME` | Empty | Sensitive. Reserved basic-auth value. Both values must be nonempty or both absent/empty. Cannot be combined with a token. |
| `FILES` | Enabled releases | Empty | Comma-separated valid case-sensitive Go globs on asset names. A blank list cannot select release assets. |
| `ARTIFACTS` | Enabled CI mode | Empty | Comma-separated exact case-sensitive Actions artifact names or GitLab job names. A blank list cannot select CI artifacts. |
| `BRANCH` | No | `main` in CI mode | Exact case-sensitive branch name. Empty uses `main` for GitHub/GitLab in CI mode. |
| `INTERVAL` | No | `SYNC_INTERVAL` | Positive whole seconds, same bound as the global interval. Explicitly empty is invalid. |
| `ENABLED` | No | `true` | `true`, `false`, `t`, `f`, `1`, or `0`. Explicitly empty is invalid. |
| `IDENTITIES` | No | Empty | Comma-separated `asset/<glob>=key` or `member/<wrapper-glob>/<member-glob>=key` rules. Max 128 rules and 16 KiB. Unique case-sensitive selectors. Keys contain 1–80 lowercase ASCII letters, digits, underscores or hyphens and start with a letter/digit. Use the same key across versions or the existing `soukarr-…` ID to link a renamed package. Blank disables mapping. |
| `DOWNLOAD_BUTTON_TYPE` | No | Automatic | `install` or `download`. Omission uses Install for a package with a Gecko ID and Download otherwise. Explicitly empty is invalid. |

No per-source package type setting exists. Both implemented providers feed
the same XPI validator.

### Marketplace branding

These are optional public display values and are unsuitable for secrets.
Omitted, empty and whitespace-only values fall back to defaults. Nonempty
display text is UTF-8 and preserved as text, including its case and spacing.

| Variable | Default | Limit |
| --- | --- | --- |
| `SOUKARR_TITLE` | Browser extensions | 120 Unicode characters |
| `SOUKARR_SUBTITLE` | Browse and install extensions for Firefox-compatible browsers. | 320 |
| `SOUKARR_SEARCH_PLACEHOLDER` | Search extensions | 120 |
| `SOUKARR_EMPTY_MESSAGE` | No extensions available yet. | 320 |
| `SOUKARR_NO_RESULTS_MESSAGE` | No matching extensions found. | 320 |

### Marketplace actions

`SOURCE_<id>_DOWNLOAD_BUTTON_TYPE` changes the link behavior, not the package
or its signature. **Install** is a normal HTTPS XPI link and can trigger the
browser installer. **Download** adds the HTML `download` attribute. Both use
the same original XPI and server MIME type. The labels themselves are fixed.
`SOUKARR_ACTIONS`, `SOUKARR_INSTALL_LABEL` and `SOUKARR_DOWNLOAD_LABEL` are not
implemented settings.

### Themes

| Variable | Required | Default | Accepted values and behavior |
| --- | --- | --- | --- |
| `SOUKARR_THEMES` | No | All six in the order below | Comma-separated theme IDs, trimmed and case-insensitive. Duplicates are ignored in order of first appearance. An empty list, empty element, or unknown ID fails validation. |
| `SOUKARR_DEFAULT_THEME` | No | First enabled theme | A single enabled ID. Blank or omitted uses the first entry. |

| ID | Name |
| --- | --- |
| `analyst-dark` | Analyst Dark |
| `analyst-light` | Analyst Light |
| `terminal` | Terminal |
| `amber` | Amber |
| `midnight` | Midnight |
| `paper` | Paper |

The frontend remembers the visitor's choice in local storage and falls back
to the configured default when that choice becomes disabled. A single
enabled theme hides the selector. If public configuration is unavailable,
the built-in branding and palettes are available as a fallback.
