"use strict";

const themeNames = new Map([
    ["analyst-dark", "Analyst Dark"],
    ["analyst-light", "Analyst Light"],
    ["terminal", "Terminal"],
    ["amber", "Amber"],
    ["midnight", "Midnight"],
    ["paper", "Paper"],
]);
const themePreferenceKey = "soukarr-theme";
const appliedThemeKey = "soukarr-applied-theme";

function storedTheme(key) {
    try {
        const id = localStorage.getItem(key);
        return themeNames.has(id) ? id : null;
    } catch {
        return null;
    }
}

function applyTheme(id) {
    document.documentElement.dataset.theme = id;
    try {
        localStorage.setItem(appliedThemeKey, id);
    } catch {
        // Theme changes work for this page when storage is unavailable.
    }
}

async function fetchMarketplaceConfig() {
    try {
        const response = await fetch("/config.json", {
            cache: "no-store", mode: "same-origin", redirect: "error", signal: AbortSignal.timeout(12000),
        });
        if (!response.ok) return null;
        const config = await response.json();
        return config?.schema_version === 1 ? config : null;
    } catch {
        return null;
    }
}

const preferredTheme = storedTheme(themePreferenceKey);
const builtInThemeIDs = [...themeNames.keys()];
// Restore the last applied palette before the stylesheet can paint the page.
// The public configuration will reconcile it with the current allowed themes.
document.documentElement.dataset.theme = storedTheme(appliedThemeKey) || preferredTheme || builtInThemeIDs[0];

const marketplaceConfig = fetchMarketplaceConfig();
const themePolicy = marketplaceConfig.then((config) => {
    const listed = Array.isArray(config?.themes) ? [...new Set(config.themes.filter((id) => themeNames.has(id)))] : [];
    const enabled = listed.length ? listed : builtInThemeIDs;
    const fallback = enabled.includes(config?.default_theme) ? config.default_theme : enabled[0];
    const selected = enabled.includes(preferredTheme) ? preferredTheme : fallback;
    applyTheme(selected);
    if (preferredTheme && preferredTheme !== selected) {
        try {
            localStorage.removeItem(themePreferenceKey);
        } catch {
            // The current page already uses the enabled default.
        }
    }
    return { enabled, selected };
});

document.addEventListener("DOMContentLoaded", async () => {
    const { enabled, selected } = await themePolicy;
    const select = document.getElementById("theme");
    select.replaceChildren(...enabled.map((id) => {
        const option = document.createElement("option");
        option.value = id;
        option.textContent = themeNames.get(id);
        return option;
    }));
    select.value = selected;
    document.getElementById("theme-control").hidden = enabled.length === 1;
    select.addEventListener("change", () => {
        if (!enabled.includes(select.value)) return;
        applyTheme(select.value);
        try {
            localStorage.setItem(themePreferenceKey, select.value);
        } catch {
            // Theme changes work for this page when storage is unavailable.
        }
    });
});
