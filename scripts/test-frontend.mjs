// Run with Node 22+ and Firefox. Use a fresh profile and only synthetic local data.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";

const extensions = ["Alpha", "Bravo", "Charlie", "Delta"].map((name, i) => ({
    id: name,
    name,
    gecko_id: i % 2 ? null : "@tool",
    source: { name, download_button_type: ["download", "install"][i] },
    download: { url: "/extensions/" + String(i).repeat(64) + ".xpi" },
}));
const files = new Map([
    ["/config.json", ["application/json", JSON.stringify({ schema_version: 1, title: "Test store" })]],
    ["/catalogue.json", ["application/json", JSON.stringify({ schema_version: 1, extensions })]],
]);
for (const [file, type] of Object.entries({
    "index.html": "text/html", "app.js": "text/javascript", "theme.js": "text/javascript",
    "style.css": "text/css", "soukarr.svg": "image/svg+xml",
})) {
    files.set(file === "index.html" ? "/" : "/" + file, [type, await readFile(new URL("../www/" + file, import.meta.url))]);
}
const server = createServer((req, res) => {
    const file = files.get(req.url);
    if (!file) return res.writeHead(404).end();
    res.writeHead(200, { "Content-Type": file[0] }).end(file[1]);
});
server.listen(0, "127.0.0.1");
await once(server, "listening");
const profile = await mkdtemp(join(tmpdir(), "soukarr-firefox-"));
const browser = spawn("firefox", ["--headless", "--no-remote", "--profile", profile, "--remote-debugging-port", "0"]);
const timeout = setTimeout(() => browser.kill(), 30000);
let socket;
try {
    const endpoint = await new Promise((resolve, reject) => {
        browser.on("error", reject);
        browser.on("exit", () => reject(new Error("Firefox exited before starting WebDriver BiDi")));
        for (const stream of [browser.stdout, browser.stderr]) {
            stream.on("data", data => {
                const match = String(data).match(/WebDriver BiDi listening on (ws:\/\/\S+)/);
                if (match) resolve(match[1] + "/session");
            });
        }
    });
    socket = new WebSocket(endpoint);
    await once(socket, "open");
    let id = 0;
    async function send(method, params = {}) {
        socket.send(JSON.stringify({ id: ++id, method, params }));
        while (true) {
            const [event] = await once(socket, "message");
            const response = JSON.parse(event.data);
            if (response.id !== id) continue;
            assert.equal(response.type, "success", response.message);
            return response.result;
        }
    }
    await send("session.new", { capabilities: {} });
    const { context } = await send("browsingContext.create", { type: "tab" });
    await send("browsingContext.navigate", { context, url: "http://127.0.0.1:" + server.address().port, wait: "complete" });
    async function evaluate(expression) {
        const result = await send("script.evaluate", { expression, target: { context }, awaitPromise: true });
        assert.equal(result.type, "success", result.exceptionDetails?.text);
        return result.result.value;
    }
    await evaluate(`new Promise(resolve => {
        const timer = setInterval(() => {
            if (document.querySelectorAll("article").length === 4 && document.title &&
                document.querySelector("#heading").textContent === "Test store") {
                clearInterval(timer);
                resolve(true);
            }
        }, 25);
    })`);
    assert.equal(await evaluate(`Array.from(document.querySelectorAll("article a.install"),
        a => a.textContent + a.hasAttribute("download")).join(",")`),
        "Downloadtrue,Installfalse,Installfalse,Downloadtrue");
    assert.equal(await evaluate(`document.querySelector("article button").click();
        document.querySelector("#details-install a[download]").textContent`), "Download");
    assert.equal(await evaluate(`document.querySelector("#details").close();
        document.querySelector("#theme").options.length`), 6);
    for (const [id, value, selector, expected] of [
        ["theme", "paper", "html", "paper"],
        ["sort", "descending", "article h2", "Delta"],
        ["search", "brav", "article h2", "Bravo"],
        ["search", "", "article h2", "Delta"],
        ["source", "alpha", "article h2", "Alpha"],
    ]) {
        assert.equal(await evaluate(`(() => {
            const control = document.getElementById("${id}");
            control.value = "${value}";
            control.dispatchEvent(new Event("${id === "search" ? "input" : "change"}"));
            const item = document.querySelector("${selector}");
            return item.dataset.theme || item.textContent;
        })()`), expected);
    }
    console.log("Firefox marketplace checks passed");
} finally {
    clearTimeout(timeout);
    socket?.close();
    if (browser.exitCode === null && browser.signalCode === null && browser.pid) {
        browser.kill();
        await once(browser, "exit");
    }
    server.close();
    await rm(profile, { recursive: true, force: true });
}
