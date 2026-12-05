import { defineConfig } from "astro/config";
import tailwindcss from "@tailwindcss/vite";

// The panel's DESIGN LAYER, not a routed site (odd/tasks/internal-panel.md, C1).
//
// Go renders every document: it mints the CSRF field per request and decides, per
// request, whether a session authorizes the page. What this project compiles is the
// CSS of `src/styles/panel.css` (the tokens of `design/system.md`) and, from T4 on,
// the islands of `src/islands/`. `web/dist` is copied into `internal/webassets/webdist`
// and embedded in the binary, which serves it at /assets/.
//
// Consequence: the only artifact that ships from here is `_astro/*.css`.
export default defineConfig({
  build: {
    // Never inline the stylesheet into the HTML. The panel resolves its CSS bundle by
    // glob at startup (internal/webassets) and renders documents without a <link> when
    // there is no build; an inlined sheet would make that resolution impossible and the
    // page would silently depend on HTML nobody ships.
    inlineStylesheets: "never",
  },
  vite: {
    plugins: [tailwindcss()],
  },
});
