package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const store = "STORE_URL=https://extensions.internal:8443"

func TestIdentityMappings(t *testing.T) {
	base := []string{store, "SOURCES_LIST=a", "SOURCE_a_ENABLED=false"}
	got, err := Parse(append(base, "Source_a_Identities=asset/Tool-*.XPI=tool,member/CI/Other.xpi=other"))
	want := []IdentityMapping{{"asset/Tool-*.XPI", "tool"}, {"member/CI/Other.xpi", "other"}}
	if err != nil || !reflect.DeepEqual(got.Sources[0].Identities, want) {
		t.Fatalf("expected case-sensitive selectors: %v, %v", got, err)
	}
	for _, bad := range []string{"asset/Tool.xpi", "asset/[=test", "tool.xpi=tool",
		"asset/tool.xpi=PrivateFixture", "asset/*.xpi=tool,asset/*.xpi=other"} {
		_, err := Parse(append(base, "SOURCE_a_IDENTITIES="+bad))
		if err == nil || !strings.Contains(err.Error(), "IDENTITIES") || strings.Contains(err.Error(), "PrivateFixture") {
			t.Fatalf("expected a safe identity configuration error, got %v", err)
		}
	}
}

func TestURLHostsAndPorts(t *testing.T) {
	tests := []struct {
		raw   string
		valid bool
	}{
		{"https://extensions.internal", true},
		{"https://extensions.internal:8443", true},
		{"https://localhost:8443", true},
		{"https://127.0.0.1", true},
		{"https://127.0.0.1:8443", true},
		{"https://[::1]", true},
		{"https://[::1]:8443", true},
		{"https://[fe80::1%25eth0]:8443", true},
		{"https://extensions.internal:1", true},
		{"HTTPS://Extensions.Internal:65535/SomePath", true},
		{"https://extensions.internal:http", false},
		{"https://extensions.internal:0", false},
		{"https://extensions.internal:-1", false},
		{"https://extensions.internal:65536", false},
		{"https://extensions.internal:999999999999999999999", false},
		{"https://extensions.internal:", false},
		{"https://extensions.internal:8443:443", false},
		{"https://:8443", false},
		{"https://::1:8443", false},
		{"https://[::1:8443", false},
		{"https://[::1]:", false},
		{"https://[::1]8443", false},
		{"https://[127.0.0.1]:8443", false},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			fields := []struct {
				key, errorField string
				get             func(Config) string
			}{
				{"STORE_URL=", "STORE_URL", func(c Config) string { return c.StoreURL }},
				{"SOURCE_a_URL=", "URL", func(c Config) string { return c.Sources[0].URL }},
				{"SOURCE_a_API_URL=", "API_URL", func(c Config) string { return c.Sources[0].APIURL }},
			}
			for _, field := range fields {
				t.Run(field.errorField, func(t *testing.T) {
					entries := []string{"STORE_URL=", "SOURCE_a_URL=", "SOURCE_a_API_URL="}
					for i, key := range entries {
						value := "https://example.test"
						if key == field.key {
							value = tt.raw
						}
						entries[i] = key + value
					}
					entries = append(entries, "SOURCES_LIST=a", "SOURCE_a_TYPE=HTTP", "SOURCE_a_TOKEN=placeholder")
					cfg, err := Parse(entries)
					if !tt.valid {
						if err == nil || !strings.Contains(err.Error(), field.errorField+":") || strings.Contains(err.Error(), tt.raw) {
							t.Fatal("expected a redacted validation error for the URL field")
						}
						return
					}
					if err != nil {
						t.Fatalf("valid URL was rejected: %v", err)
					}
					if field.get(cfg) != tt.raw {
						t.Fatal("the original URL was changed")
					}
				})
			}
		})
	}
}

func TestParseValid(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want Config
	}{
		{
			name: "GitHub release with mixed case",
			env: []string{
				"store_url=HTTPS://Extensions.Internal:8443/Store",
				"sources_list=MySource",
				"source_mysource_type=gitHub",
				"SOURCE_MYSOURCE_MODE=ReLeAsE",
				"Source_MySource_URL=https://github.com/Owner/Repository",
				"Source_MySource_API_URL=https://API.Example.org/Root",
				"Source_MySource_TOKEN= MiXeD=Token ",
				"Source_MySource_FILES=*-Firefox.zip, *.XPI",
			},
			want: Config{
				StoreURL: "HTTPS://Extensions.Internal:8443/Store", SyncInterval: time.Hour,
				Sources: []Source{{
					Name: "MySource", Type: GitHub, Mode: Release, Enabled: true, Interval: time.Hour,
					URL: "https://github.com/Owner/Repository", APIURL: "https://API.Example.org/Root",
					Token: " MiXeD=Token ", Files: []string{"*-Firefox.zip", "*.XPI"},
				}},
			},
		},
		{
			name: "ordered GitLab artifacts GitHub artifacts GitLab release and HTTP",
			env: []string{
				store, "SYNC_INTERVAL=120", "SOURCES_LIST=GL2, GH, GL1, Web",
				"SOURCE_gl2_TYPE=gitlab", "SOURCE_gl2_MODE=artifact", "SOURCE_gl2_URL=https://gitlab.com/Group/Two",
				"SOURCE_gl2_BRANCH=Release/Main", "SOURCE_gl2_ARTIFACTS=Firefox, FirefoxESR",
				"SOURCE_gl2_INTERVAL=15", "SOURCE_gl2_ENABLED=TrUe",
				"SOURCE_gh_TYPE=GITHUB", "SOURCE_gh_MODE=ARTIFACT", "SOURCE_gh_URL=https://github.com/Org/Project",
				"SOURCE_gh_ARTIFACTS=Firefox", "SOURCE_gh_ENABLED=T",
				"SOURCE_gl1_TYPE=GITLAB", "SOURCE_gl1_MODE=RELEASE", "SOURCE_gl1_URL=https://gitlab.com/Group/One",
				"SOURCE_gl1_FILES=*/Release.XPI",
				"SOURCE_web_TYPE=http", "SOURCE_web_URL=https://web.example/Catalogue?Version=Beta#Firefox",
				"SOURCE_web_USERNAME=MiXeDUser", "SOURCE_web_PASSWORD=MiXeD=Password",
			},
			want: Config{
				StoreURL: "https://extensions.internal:8443", SyncInterval: 120 * time.Second,
				Sources: []Source{
					{
						Name: "GL2", Type: GitLab, Mode: Artifact, Enabled: true, Interval: 15 * time.Second,
						URL: "https://gitlab.com/Group/Two", Branch: "Release/Main", Artifacts: []string{"Firefox", "FirefoxESR"},
					},
					{
						Name: "GH", Type: GitHub, Mode: Artifact, Enabled: true, Interval: 120 * time.Second,
						URL: "https://github.com/Org/Project", Branch: "main", Artifacts: []string{"Firefox"},
					},
					{
						Name: "GL1", Type: GitLab, Mode: Release, Enabled: true, Interval: 120 * time.Second,
						URL: "https://gitlab.com/Group/One", Files: []string{"*/Release.XPI"},
					},
					{
						Name: "Web", Type: HTTP, Enabled: true, Interval: 120 * time.Second,
						URL: "https://web.example/Catalogue?Version=Beta#Firefox", Username: "MiXeDUser", Password: "MiXeD=Password",
					},
				},
			},
		},
		{
			name: "disabled sources may omit required settings",
			env: []string{
				store, "SOURCES_LIST=Skip, Repo, Web",
				"SOURCE_skip_ENABLED=FaLsE",
				"SOURCE_repo_ENABLED=0", "SOURCE_repo_TYPE=GITLAB", "SOURCE_repo_MODE=ARTIFACT",
				"SOURCE_web_TYPE=HTTP", "SOURCE_web_URL=http://web.example/Catalogue", "SOURCE_web_API_URL=http://web.example/API",
			},
			want: Config{
				StoreURL: "https://extensions.internal:8443", SyncInterval: time.Hour,
				Sources: []Source{
					{Name: "Skip", Interval: time.Hour},
					{Name: "Repo", Type: GitLab, Mode: Artifact, Branch: "main", Interval: time.Hour},
					{
						Name: "Web", Type: HTTP, Enabled: true, Interval: time.Hour,
						URL: "http://web.example/Catalogue", APIURL: "http://web.example/API",
					},
				},
			},
		},
		{
			name: "explicitly empty sources and unrelated environment entries",
			env:  []string{store, "SOURCES_LIST=", "UNRELATED=one", "unrelated=two"},
			want: Config{StoreURL: "https://extensions.internal:8443", SyncInterval: time.Hour},
		},
		{
			name: "absent sources and largest whole-second duration",
			env:  []string{store, "SYNC_INTERVAL=9223372036"},
			want: Config{StoreURL: "https://extensions.internal:8443", SyncInterval: 9223372036 * time.Second},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.env)
			if err != nil {
				t.Fatalf("Parse failed: %v", err)
			}
			if got.StoreURL != tt.want.StoreURL || got.SyncInterval != tt.want.SyncInterval ||
				!reflect.DeepEqual(got.Sources, tt.want.Sources) {
				t.Fatal("parsed configuration differs from expected fields or source order")
			}
		})
	}
}

func TestParseInvalid(t *testing.T) {
	type invalidCase struct {
		name string
		env  []string
		want string
	}
	tests := []invalidCase{
		{"missing store URL", nil, "STORE_URL"},
		{"store URL over HTTP", []string{"STORE_URL=http://host"}, "STORE_URL: HTTPS"},
		{"store URL with credentials", []string{"STORE_URL=https://privateuser:privatepass@host"}, "STORE_URL: credentials"},
		{"store URL with query", []string{"STORE_URL=https://host/?key=privatevalue"}, "STORE_URL: query"},
		{"store URL with empty query", []string{"STORE_URL=https://host/?"}, "STORE_URL: query"},
		{"store URL with fragment", []string{"STORE_URL=https://host/#privatevalue"}, "STORE_URL: query"},
		{"store URL with empty fragment", []string{"STORE_URL=https://host/#"}, "STORE_URL: query"},
		{"duplicate global key", []string{store, "store_url=https://privatevalue"}, "STORE_URL: conflicting"},
		{"duplicate source key", []string{store, "SOURCE_a_TOKEN=privatetoken", "source_A_token=privatetoken"}, `source "A": TOKEN`},
		{"duplicate source name", []string{store, "SOURCES_LIST=Alpha,alpha"}, "duplicate source identifier"},
		{"source name with punctuation", []string{store, "SOURCES_LIST=a-b"}, "ASCII letters and digits"},
		{"source name with underscore", []string{store, "SOURCES_LIST=a_b"}, "ASCII letters and digits"},
		{"source name with non-ASCII letter", []string{store, "SOURCES_LIST=ſ"}, "ASCII letters and digits"},
		{"non-ASCII source key", []string{store, "SOURCES_LIST=s", "SOURCE_ſ_URL=https://host"}, "ASCII alphanumeric name"},
		{"malformed source key", []string{store, "SOURCE_a=https://privatevalue"}, "SOURCE_<name>_<field>"},
		{"source entry with no assignment", []string{store, "SOURCE_a_URL"}, `source "A": URL`},
		{"global entry with no assignment", []string{store, "SYNC_INTERVAL"}, "SYNC_INTERVAL"},
		{"empty source ID in list", []string{store, "SOURCES_LIST=a,,b"}, "SOURCES_LIST: empty list entry"},
		{"missing source type", []string{store, "SOURCES_LIST=a"}, `source "a": TYPE`},
		{"unknown source field", []string{store, "SOURCES_LIST=a", "SOURCE_a_TOKE=privatetoken"}, `source "A": unknown field TOKE`},
		{"unlisted source", []string{store, "SOURCE_a_ENABLED=false"}, `source "A": ENABLED`},
		{"negative global interval", []string{store, "SYNC_INTERVAL=-1"}, "SYNC_INTERVAL"},
		{"overflow in duration", []string{store, "SYNC_INTERVAL=9223372037"}, "SYNC_INTERVAL"},
		{"overflow in integer", []string{store, "SYNC_INTERVAL=18446744073709551616"}, "SYNC_INTERVAL"},
	}
	sourceTests := []struct {
		name   string
		fields []string
		want   string
	}{
		{"missing URL", []string{"TYPE=HTTP"}, "URL"},
		{"unsupported type", []string{"TYPE=privatevalue"}, "TYPE"},
		{"missing repo mode", []string{"TYPE=GITHUB", "URL=https://host"}, "MODE"},
		{"unsupported mode", []string{"TYPE=GITLAB", "MODE=privatevalue"}, "MODE"},
		{"HTTP with mode", []string{"TYPE=HTTP", "MODE=RELEASE"}, "MODE"},
		{"missing artifacts", []string{"TYPE=GITHUB", "MODE=ARTIFACT", "URL=https://host"}, "ARTIFACTS"},
		{"missing files", []string{"TYPE=GITLAB", "MODE=RELEASE", "URL=https://host"}, "FILES"},
		{"empty artifact entry", []string{"TYPE=GITLAB", "MODE=ARTIFACT", "URL=https://host", "ARTIFACTS=Build,"}, "ARTIFACTS"},
		{"invalid glob", []string{"TYPE=GITLAB", "MODE=RELEASE", "URL=https://host", "FILES=privatevalue["}, "FILES"},
		{"relative URL", []string{"TYPE=HTTP", "URL=/privatevalue"}, "URL"},
		{"non-HTTP URL", []string{"TYPE=HTTP", "URL=ftp://host/privatevalue"}, "URL"},
		{"missing URL host", []string{"TYPE=HTTP", "URL=https://:8443/privatevalue"}, "URL"},
		{"malformed source URL", []string{"TYPE=HTTP", "URL=https://host/%privatevalue"}, "URL"},
		{"unescaped whitespace in URL", []string{"TYPE=HTTP", "URL=https://host/privatevalue path"}, "URL"},
		{"source URL credentials", []string{"TYPE=HTTP", "URL=https://privateuser:privatepass@host"}, "URL: credentials"},
		{"API URL credentials", []string{"TYPE=HTTP", "URL=https://host", "API_URL=https://privateuser:privatepass@host"}, "API_URL: credentials"},
		{"malformed API URL", []string{"TYPE=HTTP", "URL=https://host", "API_URL=https://[privatevalue"}, "API_URL"},
		{"token over HTTP", []string{"TYPE=HTTP", "URL=http://host/privatevalue", "TOKEN=privatetoken"}, "URL: HTTPS"},
		{"basic auth over HTTP", []string{"TYPE=HTTP", "URL=http://host", "USERNAME=privateuser", "PASSWORD=privatepass"}, "URL: HTTPS"},
		{"authenticated API over HTTP", []string{"TYPE=HTTP", "URL=https://host", "API_URL=http://host/privatevalue", "TOKEN=privatetoken"}, "API_URL: HTTPS"},
		{"missing username", []string{"TYPE=HTTP", "PASSWORD=privatepass"}, "USERNAME and PASSWORD"},
		{"missing password", []string{"TYPE=HTTP", "USERNAME=privateuser"}, "USERNAME and PASSWORD"},
		{"ambiguous authentication", []string{"TYPE=HTTP", "TOKEN=privatetoken", "USERNAME=privateuser", "PASSWORD=privatepass"}, "TOKEN, USERNAME and PASSWORD"},
		{"invalid boolean", []string{"ENABLED=privatevalue"}, "ENABLED"},
		{"empty boolean", []string{"ENABLED="}, "ENABLED"},
		{"zero interval", []string{"INTERVAL=0"}, "INTERVAL"},
		{"fractional interval", []string{"INTERVAL=1.5"}, "INTERVAL"},
		{"interval with a unit", []string{"INTERVAL=1s"}, "INTERVAL"},
		{"empty interval", []string{"INTERVAL="}, "INTERVAL"},
		{"interval overflow", []string{"INTERVAL=9223372037"}, "INTERVAL"},
		{"disabled source with invalid field value", []string{"ENABLED=false", "URL=https://[privatevalue"}, "URL"},
	}
	for _, tt := range sourceTests {
		env := []string{store, "SOURCES_LIST=a"}
		for _, field := range tt.fields {
			env = append(env, "SOURCE_a_"+field)
		}
		tests = append(tests, invalidCase{tt.name, env, `source "a": ` + tt.want})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.env)
			if err == nil {
				t.Fatal("Parse unexpectedly succeeded")
			}
			for _, secret := range []string{"privateuser", "privatepass", "privatetoken", "privatevalue"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("error contains a sensitive value")
				}
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestDownloadButtonType(t *testing.T) {
	for _, value := range []string{"InSTall", "DOWNLOAD", "", "invalid-secret"} {
		cfg, err := Parse([]string{"STORE_URL=https://example.test", "SOURCES_LIST=a", "SOURCE_A_ENABLED=false", "source_a_download_button_type=" + value})
		if value == "" || value == "invalid-secret" {
			if err == nil || strings.Contains(err.Error(), "invalid-secret") {
				t.Fatalf("unsafe or missing validation error: %v", err)
			}
		} else if err != nil || cfg.Sources[0].DownloadButtonType != strings.ToLower(value) {
			t.Fatalf("button type %q: %v", value, err)
		}
	}
}
