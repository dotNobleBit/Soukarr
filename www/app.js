"use strict";

const byId = (id) => document.getElementById(id);
const search = byId("search");
const source = byId("source");
const sort = byId("sort");
const details = byId("details");
const names = new Intl.Collator(undefined, { sensitivity: "base", numeric: true });
const dateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeZone: "UTC" });
const numberFormat = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

const defaultBranding = {
    title: "Browser extensions",
    subtitle: "Browse and install extensions for Firefox-compatible browsers.",
    search_placeholder: "Search extensions",
    empty_message: "No extensions available yet.",
    no_results_message: "No matching extensions found.",
};
let branding = defaultBranding;
let catalogue = null;
let loading = false;
let loadError = "";

function element(tag, className, content) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (content !== undefined) node.textContent = content;
    return node;
}

const text = (value) => typeof value === "string" ? value.trim() : "";
const fold = (value) => value.toLowerCase();

async function loadBranding() {
    const config = await marketplaceConfig;
    if (!config) return;
    const read = (key, max) => {
        const value = config[key];
        return typeof value === "string" && value.length <= max * 2 && value.trim() && [...value].length <= max
            ? value : defaultBranding[key];
    };
    branding = {
        title: read("title", 120),
        subtitle: read("subtitle", 320),
        search_placeholder: read("search_placeholder", 120),
        empty_message: read("empty_message", 320),
        no_results_message: read("no_results_message", 320),
    };
    byId("heading").textContent = branding.title;
    byId("subtitle").textContent = branding.subtitle;
    byId("search-label").textContent = search.placeholder = branding.search_placeholder;
    if (catalogue) renderCatalogue();
}

// Validate the original path as well as the parsed URL. URL parsing can
// normalize dot segments before an origin or directory check sees them.
function localFile(value, directory, extension) {
    if (typeof value !== "string" || /[\\\u0000-\u0020\u007f]/.test(value)) return null;
    const match = /^(?:https?:\/\/[^/]+)?(\/(?!\/)[^?#]*)$/i.exec(value);
    if (!match || /[?#]/.test(value)) return null;
    try {
        const url = new URL(value, location.origin);
        if (url.origin !== location.origin || url.username || url.password ||
            url.pathname !== match[1] || !url.pathname.startsWith(`/${directory}/`)) return null;
        const [root, ...parts] = url.pathname.slice(1).split("/").map(decodeURIComponent);
        const filename = parts.at(-1);
        if (root !== directory || !filename || !extension.test(filename)) return null;
        if (parts.some((part) => !part || part === "." || part === ".." || /[\\/%?#\u0000-\u001f\u007f]/.test(part))) return null;
        return url.pathname;
    } catch {
        return null;
    }
}

function readExtension(entry) {
    if (!entry || typeof entry !== "object" || !text(entry.id)) return null;
    const id = text(entry.id);
    // Older version-1 catalogues used the Gecko ID as their only ID.
    const declaredID = Object.hasOwn(entry, "gecko_id") ? text(entry.gecko_id) : id;
    const geckoID = declaredID.length <= 80 &&
        /^(\{[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}\}|[a-z0-9._-]*@[a-z0-9._-]+)$/i.test(declaredID)
        ? declaredID : "";
    const name = text(entry.name) || id;
    const description = text(entry.description);
    const author = text(entry.author);
    const sourceName = text(entry.source?.name);
    const published = typeof entry.published_at === "string" ? Date.parse(entry.published_at) : NaN;
    const size = entry.download?.size;
    const checksum = text(entry.download?.sha256);
    return {
        id, geckoID, name, description, author, sourceName,
        buttonType: entry.source?.download_button_type,
        version: text(entry.version),
        icon: localFile(entry.icon, "assets", /.+\.(avif|gif|ico|jpe?g|png|webp)$/i),
        install: localFile(entry.download?.url, "extensions", /.+\.xpi$/i),
        size: Number.isSafeInteger(size) && size >= 0 ? size : null,
        sha256: /^[0-9a-f]{64}$/i.test(checksum) ? checksum.toLowerCase() : "",
        published: Number.isFinite(published) ? published : null,
        searchText: fold([name, description, author, id, geckoID].join(" ")),
    };
}

function packageSize(size) {
    if (size === null) return "";
    const units = ["bytes", "KiB", "MiB", "GiB", "TiB", "PiB"];
    let unit = 0;
    while (size >= 1024 && unit < units.length - 1) {
        size /= 1024;
        unit++;
    }
    return size === 1 && unit === 0 ? "1 byte" : `${numberFormat.format(size)} ${units[unit]}`;
}

function installAction(item) {
    const install = item.buttonType === "install" || (item.buttonType !== "download" && item.geckoID);
    const action = install ? "Install" : "Download";
    if (!item.install) return element("span", "install-unavailable", `${action} unavailable`);
    const link = element("a", "install", action);
    link.href = item.install;
    if (!install) link.download = "";
    link.setAttribute("aria-label", `${action} ${item.name}`);
    return link;
}

function extensionCard(item) {
    const card = element("article", "extension-card");
    const header = element("div", "card-heading");
    const icon = element("div", "card-icon", Array.from(item.name)[0]?.toUpperCase() || "?");
    icon.setAttribute("aria-hidden", "true");
    if (item.icon) {
        const image = element("img");
        image.alt = "";
        image.loading = "lazy";
        image.addEventListener("load", () => icon.classList.add("has-image"), { once: true });
        image.addEventListener("error", () => image.remove(), { once: true });
        image.src = item.icon;
        icon.append(image);
    }
    header.append(icon, element("h2", "", item.name));

    const actions = element("div", "card-actions");
    const button = element("button", "", "Details");
    button.type = "button";
    button.setAttribute("aria-label", `Details for ${item.name}`);
    button.addEventListener("click", () => showDetails(item));
    actions.append(installAction(item), button);
    card.append(
        header, element("p", "card-description", item.description || "No description available."),
        element("p", "card-meta", item.version ? `Version ${item.version}` : "Version unavailable"), actions,
    );
    return card;
}

function showDetails(item) {
    byId("details-name").textContent = item.name;
    byId("details-description").textContent = item.description || "No description available.";
    byId("details-compatibility").hidden = Boolean(item.geckoID);
    const meta = byId("details-meta");
    meta.replaceChildren();
    const status = byId("copy-status");
    status.textContent = "";
    const fields = [
        ["Version", item.version, { technical: true }],
        ["Author", item.author],
        ["Firefox extension ID", item.geckoID, { technical: true, copyName: "Firefox extension ID" }],
        ["Package size", packageSize(item.size), { technical: true }],
        ["File format", item.install ? "XPI" : "", { technical: true }],
        ["Published (UTC)", item.published === null ? "" : dateFormat.format(item.published)],
        ["SHA-256", item.sha256, { technical: true, copyName: "checksum" }],
    ];
    for (const [label, value, { technical, copyName } = {}] of fields) {
        const definition = element("dd", technical ? "technical-value" : "", value || "Unavailable");
        if (copyName && value) {
            const button = element("button", "", `Copy ${copyName}`);
            button.type = "button";
            button.addEventListener("click", async () => {
                try {
                    await navigator.clipboard.writeText(value);
                    status.textContent = `Copied ${copyName}.`;
                } catch {
                    status.textContent = "Clipboard unavailable. Select the value to copy it manually.";
                }
            });
            definition.append(button);
        }
        meta.append(element("dt", "", label), definition);
    }
    byId("details-install").replaceChildren(installAction(item));
    details.showModal();
}

function setSourceOptions(items) {
    const sources = new Map();
    for (const item of items) {
        if (item.sourceName) sources.set(fold(item.sourceName), item.sourceName);
    }
    const previous = source.value;
    if (previous && !sources.has(previous)) {
        sources.set(previous, source.selectedOptions[0].textContent);
    }
    const entries = [...sources].sort((a, b) => names.compare(a[1], b[1]));
    const options = [["", "All sources"], ...entries].map(([value, name]) => {
        const option = element("option", "", name);
        option.value = value;
        return option;
    });
    source.replaceChildren(...options);
    source.value = previous;
}

function showEmpty(title, message, action = "") {
    const empty = byId("empty");
    empty.hidden = !title;
    empty.classList.toggle("is-error", action === "retry");
    byId("empty-title").textContent = title;
    const description = byId("empty-description");
    description.textContent = message;
    description.hidden = !message;
    byId("reset").hidden = action !== "reset";
    byId("retry").hidden = action !== "retry";
}

function renderCatalogue() {
    const grid = byId("grid");
    const count = byId("count");
    if (!catalogue) {
        count.textContent = loading ? "Loading catalogue…" : "Catalogue unavailable";
        showEmpty(loadError ? "Could not load the catalogue" : "", loadError, "retry");
        return;
    }
    const query = fold(search.value.trim());
    const items = catalogue.items.filter((item) => item.searchText.includes(query) &&
        (!source.value || fold(item.sourceName) === source.value));
    items.sort((a, b) => {
        const byName = names.compare(a.name, b.name);
        if (sort.value === "descending") return -byName;
        if (sort.value === "recent") return (b.published ?? -Infinity) - (a.published ?? -Infinity) || byName;
        return byName;
    });
    const total = catalogue.items.length;
    const noun = total === 1 ? "item" : "items";
    count.textContent = total === 0 ? "Showing 0 items" : `Showing ${items.length} of ${total} ${noun}`;
    const cards = document.createDocumentFragment();
    for (const item of items) cards.append(extensionCard(item));
    grid.replaceChildren(cards);
    if (total === 0) {
        showEmpty(branding.empty_message, "");
    } else if (items.length === 0) {
        showEmpty(branding.no_results_message, "Try a different search or reset your filters.", "reset");
    } else {
        showEmpty("", "");
    }
}

class CatalogueError extends Error {}

async function refreshCatalogue() {
    if (loading) return;
    loading = true;
    loadError = "";
    if (!catalogue) renderCatalogue();
    const warning = byId("warning");
    try {
        const response = await fetch("/catalogue.json", {
            cache: "no-store", mode: "same-origin", redirect: "error", signal: AbortSignal.timeout(12000),
        });
        if (!response.ok) throw new CatalogueError("The catalogue could not be fetched.");
        const result = await response.json().catch(() => { throw new CatalogueError("The catalogue is not valid JSON."); });
        if (!result || result.schema_version !== 1) throw new CatalogueError("The catalogue version is unsupported.");
        if (!Array.isArray(result.extensions)) throw new CatalogueError("The catalogue is missing its item list.");

        const items = [];
        const seen = new Set();
        for (const entry of result.extensions) {
            const item = readExtension(entry);
            if (!item || seen.has(item.id)) continue;
            seen.add(item.id);
            items.push(item);
        }
        const fingerprint = JSON.stringify(items);
        if (!catalogue || catalogue.fingerprint !== fingerprint) {
            catalogue = { items, fingerprint };
            setSourceOptions(items);
            renderCatalogue();
        }
        const skipped = result.extensions.length - items.length;
        warning.textContent = skipped ? `${skipped} invalid catalogue ${skipped === 1 ? "entry was" : "entries were"} skipped.` : "";
    } catch (error) {
        loadError = error instanceof CatalogueError ? error.message : "The catalogue request failed.";
        warning.textContent = catalogue ? `${loadError} Showing the last loaded catalogue.` : "";
    } finally {
        loading = false;
        warning.classList.toggle("is-error", Boolean(loadError));
        warning.hidden = !warning.textContent;
        if (!catalogue) renderCatalogue();
    }
}

search.addEventListener("input", renderCatalogue);
source.addEventListener("change", renderCatalogue);
sort.addEventListener("change", renderCatalogue);
byId("reset").addEventListener("click", () => {
    search.value = source.value = "";
    sort.value = "ascending";
    renderCatalogue();
    search.focus();
});
byId("retry").addEventListener("click", refreshCatalogue);
loadBranding();
refreshCatalogue();
setInterval(refreshCatalogue, 60000);
