const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

function loadMarketplace(fetchResponse = () => new Promise(() => {}), localStorage) {
    const elements = new Map();
    const documentEvents = new Map();
    const node = () => ({
        attributes: {},
        children: [],
        dataset: {},
        listeners: new Map(),
        value: "",
        classList: { toggle() {} },
        append(...children) { this.children.push(...children); },
        replaceChildren(...children) { this.children = children; },
        addEventListener(event, listener) { this.listeners.set(event, listener); },
        focus() { this.focused = true; },
        setAttribute(name, value) { this.attributes[name] = value; },
        showModal() {},
        set innerHTML(_) { throw new Error("Marketplace text must not be parsed as HTML"); },
    });
    const document = {
        documentElement: node(),
        createElement: node,
        createDocumentFragment: node,
        addEventListener(event, listener) { documentEvents.set(event, listener); },
        getElementById(id) {
            if (!elements.has(id)) elements.set(id, node());
            return elements.get(id);
        },
    };
    const script = ["theme.js", "app.js"].map((file) => readFileSync(join(__dirname, "../www", file), "utf8")).join("\n");
    const app = vm.runInNewContext(script + "\n;({ readExtension, extensionCard, showDetails, renderCatalogue })", {
        document,
        location: { origin: "https://extensions.internal:8443" },
        URL,
        AbortSignal,
        localStorage,
        fetch: fetchResponse,
        setInterval() {},
    });
    const initialTheme = document.documentElement.dataset.theme;
    const themeReady = documentEvents.get("DOMContentLoaded")();
    return { app, elements, root: document.documentElement, initialTheme, themeReady };
}

const download = { url: "/extensions/extension.xpi" };
const catalogueID = "soukarr-" + "a".repeat(64);

test("an ID-less extension has a download and compatibility warning", () => {
    const { app, elements } = loadMarketplace();
    const item = app.readExtension({
        id: catalogueID, gecko_id: null, name: "Extension", download: { ...download, size: 1024 },
    });
    const card = app.extensionCard(item);
    const link = card.children.at(-1).children[0];
    assert.equal(link.textContent, "Download");
    assert.equal(link.attributes["aria-label"], "Download Extension");
    assert.equal(link.href, download.url);
    assert.equal(link.download, "");
    app.showDetails(item);
    const detailsLink = elements.get("details-install").children[0];
    assert.equal(detailsLink.textContent, "Download");
    assert.equal(detailsLink.attributes["aria-label"], "Download Extension");
    assert.equal(elements.get("details-compatibility").hidden, false);
    const metadata = elements.get("details-meta").children.map((field) => field.textContent);
    const sizeIndex = metadata.indexOf("Package size");
    assert.deepEqual(metadata.slice(sizeIndex, sizeIndex + 4), ["Package size", "1 KiB", "File format", "XPI"]);
    assert.equal(metadata[metadata.indexOf("Firefox extension ID") + 1], "Unavailable");
    assert.equal(metadata.includes(catalogueID), false);
});

test("unavailable downloads do not claim a file format", () => {
    const { app, elements } = loadMarketplace();
    for (const link of [undefined, { url: "/extensions/extension.zip" }]) {
        const item = app.readExtension({ id: catalogueID, gecko_id: null, name: "Extension", download: link });
        app.showDetails(item);
        assert.equal(elements.get("details-install").children[0].textContent, "Download unavailable");
        const metadata = elements.get("details-meta").children.map((field) => field.textContent);
        assert.equal(metadata[metadata.indexOf("File format") + 1], "Unavailable");
    }
});

test("old catalogue IDs and newly declared Gecko IDs remain searchable", () => {
    const { app, elements } = loadMarketplace();
    for (const identity of [{ id: "@example" }, { id: catalogueID, gecko_id: "@example" }]) {
        const item = app.readExtension({ ...identity, name: "Extension", download });
        assert.equal(item.geckoID, "@example");
        assert.equal(item.searchText.includes("@example"), true);
        app.showDetails(item);
        assert.equal(elements.get("details-compatibility").hidden, true);
        const link = elements.get("details-install").children[0];
        assert.equal(link.textContent, "Install");
        assert.equal(link.attributes["aria-label"], "Install Extension");
        assert.equal(Object.hasOwn(link, "download"), false);
    }
});

const catalogue = { schema_version: 1, extensions: [{ id: "@example", name: "Example", download }] };
const response = (data) => ({ ok: true, json: async () => data });
const settle = () => new Promise(setImmediate);

const themeIDs = ["analyst-dark", "analyst-light", "terminal", "amber", "midnight", "paper"];
const withThemePolicy = (policy) => async (path) => path === "/config.json"
    ? response({ schema_version: 1, ...policy }) : response(catalogue);

test("the built-in palettes are selectable when public configuration is unavailable", async () => {
    const { root, elements, themeReady } = loadMarketplace(async (path) => path === "/config.json"
        ? { ok: false } : response(catalogue));
    await themeReady;
    const select = elements.get("theme");
    assert.equal(root.dataset.theme, "analyst-dark");
    assert.deepEqual(select.children.map((option) => option.value), themeIDs);
    assert.deepEqual(select.children.map((option) => option.textContent),
        ["Analyst Dark", "Analyst Light", "Terminal", "Amber", "Midnight", "Paper"]);
    for (const theme of themeIDs) {
        select.value = theme;
        select.listeners.get("change")();
        assert.equal(root.dataset.theme, theme);
    }
});

test("only enabled themes are offered, with the default applied and a single theme hidden", async () => {
    const multi = loadMarketplace(withThemePolicy({ themes: ["amber", "<style>", "midnight", "amber"], default_theme: "midnight" }));
    await multi.themeReady;
    assert.deepEqual(multi.elements.get("theme").children.map((option) => option.value), ["amber", "midnight"]);
    assert.equal(multi.elements.get("theme-control").hidden, false);
    assert.equal(multi.root.dataset.theme, "midnight");
    multi.elements.get("theme").value = "<style>";
    multi.elements.get("theme").listeners.get("change")();
    assert.equal(multi.root.dataset.theme, "midnight");

    const single = loadMarketplace(withThemePolicy({ themes: ["paper"], default_theme: "terminal" }));
    await single.themeReady;
    assert.equal(single.root.dataset.theme, "paper");
    assert.equal(single.elements.get("theme-control").hidden, true);
});

test("a saved selection is restored early and removed when disabled", async () => {
    const items = new Map();
    const storage = { getItem: items.get.bind(items), setItem: items.set.bind(items), removeItem: items.delete.bind(items) };
    const policy = { themes: ["paper", "terminal"], default_theme: "paper" };
    const first = loadMarketplace(withThemePolicy(policy), storage);
    await first.themeReady;
    const select = first.elements.get("theme");
    select.value = "terminal";
    select.listeners.get("change")();
    assert.equal(first.root.dataset.theme, "terminal");
    assert.equal(items.get("soukarr-theme"), "terminal");

    const next = loadMarketplace(withThemePolicy(policy), storage);
    assert.equal(next.initialTheme, "terminal");
    await next.themeReady;
    assert.equal(next.root.dataset.theme, "terminal");

    const disabled = loadMarketplace(withThemePolicy({ themes: ["amber", "paper"], default_theme: "paper" }), storage);
    await disabled.themeReady;
    assert.equal(disabled.root.dataset.theme, "paper");
    assert.equal(disabled.elements.get("theme").value, "paper");
    assert.equal(items.has("soukarr-theme"), false);
});

test("branding applies as literal text while catalogue cards and search still render", async () => {
    const title = '  Dépôt  <img src="/unexpected"> 🧰  ';
    const search = "Trouver un paquet";
    const { app, elements } = loadMarketplace(async (path) => response(path === "/config.json" ? {
        schema_version: 1, title, subtitle: "Logiciels internes", search_placeholder: search,
        empty_message: "Catalogue vide", no_results_message: "<b>Aucun résultat</b>",
    } : catalogue));
    await settle();
    assert.equal(elements.get("heading").textContent, title);
    assert.equal(elements.get("subtitle").textContent, "Logiciels internes");
    assert.equal(elements.get("search").placeholder, search);
    assert.equal(elements.get("search-label").textContent, search);
    assert.equal(elements.get("count").textContent, "Showing 1 of 1 item");
    assert.equal(elements.get("grid").children[0].children.length, 1);
    elements.get("search").value = "no match";
    app.renderCatalogue();
    assert.equal(elements.get("count").textContent, "Showing 0 of 1 item");
    assert.equal(elements.get("empty-title").textContent, "<b>Aucun résultat</b>");
    assert.equal(elements.get("reset").hidden, false);
});

test("branding uses defaults when config is missing or malformed", async () => {
    for (const config of [
        { ok: false },
        { ok: true, json: async () => { throw new SyntaxError("Invalid JSON"); } },
        response({ schema_version: 2, empty_message: "Unknown schema" }),
        response({ schema_version: 1, empty_message: "🧰".repeat(321) }),
    ]) {
        const { elements } = loadMarketplace(async (path) => path === "/config.json"
            ? config : response({ schema_version: 1, extensions: [] }));
        await settle();
        assert.equal(elements.get("empty-title").textContent, "No extensions available yet.");
        assert.equal(elements.get("count").textContent, "Showing 0 items");
    }
});

test("catalogue count reports the number shown and the plural total", async () => {
    const { app, elements } = loadMarketplace(async (path) => path === "/config.json" ? { ok: false } : response({
        ...catalogue, extensions: [...catalogue.extensions, { id: "@another", name: "Another", download }],
    }));
    await settle();
    assert.equal(elements.get("count").textContent, "Showing 2 of 2 items");
    elements.get("search").value = "another";
    app.renderCatalogue();
    assert.equal(elements.get("count").textContent, "Showing 1 of 2 items");
});

test("source filtering works with search and sorting while cards and details omit source metadata", async () => {
    const item = (name, source, type, published_at) => ({
        id: `@${name.split(" ")[0]}`, name, source: { name: source, type }, published_at, download,
    });
    const extensions = [
        item("Zeta tool", "Team", "GITHUB", "2026-01-01"),
        item("Alpha tool", "Team", "GITLAB", "2026-02-01"),
        item("Beta tool", "Other", "HTTP", "2026-03-01"),
        item("Guide", "Team", "GITHUB", "2026-04-01"),
    ];
    const { app, elements } = loadMarketplace(async (path) => path === "/config.json"
        ? { ok: false } : response({ schema_version: 1, extensions }));
    await settle();

    const source = elements.get("source");
    const search = elements.get("search");
    const sort = elements.get("sort");
    const count = elements.get("count");
    const cards = () => elements.get("grid").children[0].children;
    const headings = () => cards().map((card) => card.children[0].children[1].textContent);
    const renderedText = (node) => [node.textContent, ...node.children.flatMap(renderedText)].join(" ");

    assert.equal(elements.has("provider"), false);
    assert.equal(source.value, "");
    assert.deepEqual(source.children.map((option) => option.textContent), ["All sources", "Other", "Team"]);
    assert.equal(count.textContent, "Showing 4 of 4 items");

    source.value = "team";
    source.listeners.get("change")();
    assert.equal(count.textContent, "Showing 3 of 4 items");
    search.value = "tool";
    search.listeners.get("input")();
    assert.equal(count.textContent, "Showing 2 of 4 items");
    assert.deepEqual(headings(), ["Alpha tool", "Zeta tool"]);
    for (const card of cards()) {
        assert.doesNotMatch(renderedText(card), /Team|GitHub|GitLab/);
    }
    app.showDetails(app.readExtension(extensions[0]));
    assert.doesNotMatch(renderedText(elements.get("details-meta")), /Source|Team|GitHub/);

    sort.value = "descending";
    sort.listeners.get("change")();
    assert.deepEqual(headings(), ["Zeta tool", "Alpha tool"]);
    sort.value = "recent";
    sort.listeners.get("change")();
    assert.deepEqual(headings(), ["Alpha tool", "Zeta tool"]);

    elements.get("reset").listeners.get("click")();
    assert.equal(source.value, "");
    assert.equal(search.value, "");
    assert.equal(sort.value, "ascending");
    assert.equal(count.textContent, "Showing 4 of 4 items");
    assert.equal(search.focused, true);
});

test("branding can arrive after an empty catalogue has rendered", async () => {
    let resolveConfig;
    const pending = new Promise((resolve) => { resolveConfig = resolve; });
    const { elements } = loadMarketplace(async (path) => path === "/config.json"
        ? pending : response({ schema_version: 1, extensions: [] }));
    await settle();
    assert.equal(elements.get("empty-title").textContent, "No extensions available yet.");
    resolveConfig(response({ schema_version: 1, empty_message: "Catalogue vide" }));
    await settle();
    assert.equal(elements.get("empty-title").textContent, "Catalogue vide");
    assert.equal(elements.get("search").placeholder, "Search extensions");
});
