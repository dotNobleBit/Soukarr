"""Isolated Compose smoke test. Uses only synthetic TLS, GitHub responses and XPIs."""
import hashlib
import io
import json
from pathlib import Path
import secrets
import ssl
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import zipfile

ROOT = Path(__file__).resolve().parents[1]


def standalone(image):
    """Start with no host mounts or Compose and trust only the generated leaf."""
    container = subprocess.check_output([
        "docker", "run", "-d", "--read-only", "-p", "127.0.0.1::443",
        "-e", "store_url=https://127.0.0.1:8443", image,
    ], text=True).strip()
    try:
        cert = subprocess.check_output([
            "docker", "exec", container, "sh", "-ec",
            "until nc -z 127.0.0.1 443; do sleep 0.1; done; cat /dev/shm/nginx/server.crt",
        ], text=True, timeout=15)
        context = ssl.create_default_context(cadata=cert)
        address = subprocess.check_output(["docker", "port", container, "443"], text=True).strip()
        with urllib.request.urlopen("https://" + address + "/catalogue.json", context=context, timeout=5) as response:
            assert json.load(response)["extensions"] == []
        # If Nginx exits unexpectedly, the supervisor should stop sync and fail.
        subprocess.run(["docker", "exec", "--user", "101", container,
                        "sh", "-ec", 'kill -TERM "$(cat /dev/shm/nginx/nginx.pid)"'], check=True)
        assert subprocess.check_output(["docker", "wait", container], text=True, timeout=15).strip() == "1"
    finally:
        subprocess.run(["docker", "rm", "-f", container], check=True)


def test(work):
    project = "soukarrtest" + secrets.token_hex(8)

    def compose(*args):
        return subprocess.check_output(
            ["docker", "compose", "-p", project, "-f", "compose.yaml", *args],
            cwd=work, text=True,
        ).strip()

    certs = work / "certs"
    certs.mkdir()
    subprocess.run([
        "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
        "-subj", "/CN=upstream", "-addext", "subjectAltName=DNS:upstream,IP:127.0.0.1",
        "-keyout", certs / "server.key", "-out", certs / "server.crt",
    ], check=True, stderr=subprocess.DEVNULL)
    context = ssl.create_default_context(cafile=certs / "server.crt")
    config = (ROOT / "docker-compose.yaml").read_text()
    # Keep the fixture local and avoid colliding with an existing deployment.
    assert '"443:443"' in config
    config = config.replace('"443:443"', '"127.0.0.1::443"')
    config = config.replace("    build: .", f"""    build: "{ROOT.as_posix()}"
    depends_on: [upstream]""").replace("    volumes:", """    volumes:
      - ./certs/server.crt:/ca.crt:ro""", 1)
    config += """
  upstream:
    image: nginx:alpine@sha256:25a0ee122bb000ec1286aa01f6dd34c8e01fb1a2c730e723398c513093cdc2c8
    volumes:
      - ./api.conf:/etc/nginx/conf.d/default.conf:ro
      - ./certs:/tls:ro
      - ./api:/api:ro
"""
    (work / "compose.yaml").write_text(config)
    (work / "api.conf").write_text("""
server {
    listen 443 ssl;
    ssl_certificate /tls/server.crt;
    ssl_certificate_key /tls/server.key;
    location = /repos/org/demo/releases { alias /api/releases; }
    location = /repos/org/demo/releases/1/assets { alias /api/assets; }
    location = /repos/org/demo/releases/assets/2 { alias /api/tool; }
    location = /repos/org/other/releases { alias /api/releases; }
    location = /repos/org/other/releases/1/assets { alias /api/other-assets; }
    location = /repos/org/other/releases/assets/3 { alias /api/other-tool; }
}
""")
    env = """STORE_URL=https://127.0.0.1
SSL_CERT_FILE=/ca.crt
SYNC_INTERVAL=2
SOURCES_LIST=test
SOURCE_test_TYPE=github
SOURCE_test_MODE=release
SOURCE_test_URL=https://upstream/org/demo
SOURCE_test_API_URL=https://upstream
SOURCE_test_FILES=*.xpi
SOURCE_test_DOWNLOAD_BUTTON_TYPE=Download
SOURCE_test_TOKEN=synthetic-only
"""
    (work / ".env").write_text(env)
    api = work / "api"
    api.mkdir()
    (api / "releases").write_text('[{"id":1,"published_at":"2025-01-01T00:00:00Z"}]')

    def release(version):
        data = io.BytesIO()
        with zipfile.ZipFile(data, "w") as archive:
            archive.writestr("manifest.json", json.dumps({
                "manifest_version": 3, "name": "Tool", "version": version,
                "browser_specific_settings": {"gecko": {"id": "@tool"}},
            }))
        payload = data.getvalue()
        (api / "tool").write_bytes(payload)
        (api / "assets").write_text(json.dumps([{
            "id": 2, "name": "tool.xpi", "size": len(payload),
            "digest": "sha256:" + hashlib.sha256(payload).hexdigest(),
        }]))
        return payload

    def fetch(path):
        return urllib.request.urlopen(base + path, context=context, timeout=3)

    def wait_for(versions):
        for _ in range(80):
            try:
                items = json.load(fetch("/catalogue.json"))["extensions"]
                if [item["version"] for item in items] == versions:
                    return items
            except (urllib.error.URLError, ConnectionError, TimeoutError):
                pass
            time.sleep(0.25)
        raise AssertionError(f"catalogue never reached {versions}")

    def missing(path):
        try:
            fetch(path)
        except urllib.error.HTTPError as error:
            assert error.code == 404
            return
        raise AssertionError(path)

    payload = release("1")
    try:
        compose("up", "-d", "--build")
        standalone(compose("images", "-q", "soukarr"))
        base = "https://" + compose("port", "soukarr", "443")
        item, = wait_for(["1"])
        assert item["source"]["download_button_type"] == "download"
        link = item["download"]["url"]
        response = fetch(link)
        assert response.headers["Content-Type"] == "application/x-xpinstall"
        assert response.headers["X-Content-Type-Options"] == "nosniff"
        assert response.read() == payload
        assert len(json.load(fetch("/config.json"))["themes"]) == 6
        assert b"Content-Security-Policy" in fetch("/").read()
        assert b"Soukarr" in fetch("/").read()
        assert fetch("/soukarr.svg").status == 200
        for path in ["/.writer", "/.publishing/test", "/private/inventory.json", "/tmp/test", "/updates/tool.json"]:
            missing(path)
        compose("exec", "-T", "--user", "101", "soukarr", "sh", "-ec",
                'cd /dev/shm/soukarr/public && test -f catalogue.json '
                '&& ! touch write-probe 2>/dev/null && ! test -r ../.writer '
                '&& ! test -x ../.publishing && ! test -x /tmp/private '
                '&& ! test -r /proc/1/environ')
        processes = compose("top", "soukarr")
        assert "nginx: master" in processes and "/soukarr" in processes
        time.sleep(3)
        assert "artifacts_skipped=1" in compose("logs", "soukarr")
        release("2")
        current, = wait_for(["2"])
        assert fetch(link).read() == payload
        (api / "assets").unlink()
        time.sleep(3)
        wait_for(["2"])
        compose("restart", "soukarr")
        base = "https://" + compose("port", "soukarr", "443")
        wait_for([])
        missing(link)
        missing(current["download"]["url"])
        release("3")
        wait_for(["3"])
        (api / "assets").write_text("[]")
        wait_for([])
        release("4")
        wait_for(["4"])
        (work / ".env").write_text("STORE_URL=https://127.0.0.1\nSOURCES_LIST=\nSOUKARR_TITLE=Empty\n")
        compose("up", "-d", "--force-recreate", "soukarr")
        base = "https://" + compose("port", "soukarr", "443")
        wait_for([])
        assert json.load(fetch("/config.json"))["title"] == "Empty"
        compose("stop", "soukarr")
        assert "shutting down gracefully" in compose("logs", "soukarr")
        compose("down")
        (work / ".env").write_text(env)
        compose("up", "-d")
        base = "https://" + compose("port", "soukarr", "443")
        wait_for(["4"])

        data = io.BytesIO()
        with zipfile.ZipFile(data, "w") as archive:
            archive.writestr("manifest.json", json.dumps({
                "manifest_version": 3, "name": "Zed", "version": "5",
                "browser_specific_settings": {"gecko": {"id": "@zed"}},
            }))
        (api / "other-tool").write_bytes(data.getvalue())
        (api / "other-assets").write_text('[{"id":3,"name":"zed.xpi"}]')
        source = "\n".join(line for line in env.splitlines() if line.startswith("SOURCE_test_"))
        source = source.replace("SOURCE_test_", "SOURCE_second_").replace("/org/demo", "/org/other")
        (work / ".env").write_text(env.replace("SOURCES_LIST=test", "SOURCES_LIST=test,second") + source
                                   + "\nSOUKARR_THEMES=paper,terminal\nSOUKARR_DEFAULT_THEME=terminal\n")
        compose("up", "-d", "--force-recreate", "soukarr")
        base = "https://" + compose("port", "soukarr", "443")
        assert [item["source"]["name"] for item in wait_for(["4", "5"])] == ["test", "second"]
        branding = json.load(fetch("/config.json"))
        assert branding["themes"] == ["paper", "terminal"] and branding["default_theme"] == "terminal"
        print("Standalone Docker and isolated Compose lifecycle passed")
    except Exception:
        print(compose("logs", "--tail", "20", "soukarr"))
        raise
    finally:
        compose("down", "--volumes", "--rmi", "local")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="soukarr-test-") as directory:
        test(Path(directory))
