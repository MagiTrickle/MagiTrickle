import { readFileSync } from "node:fs";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";
import { ViteMinifyPlugin } from "vite-plugin-minify";

const { name: APP_TITLE } = JSON.parse(
  readFileSync(new URL("./static/manifest.json", import.meta.url), "utf8"),
) as { name: string };

export default defineConfig(() => ({
  plugins: [
    svelte({
      onwarn(warning, defaultHandler) {
        if (warning.code === "a11y_interactive_supports_focus") return;
        if (warning.code === "a11y_click_events_have_key_events") return;
        if (warning.code === "a11y_no_static_element_interactions") return;

        defaultHandler(warning);
      },
    }),
    {
      name: "app-title",
      transformIndexHtml: (html) => html.replace(/%APP_TITLE%/g, APP_TITLE),
    },
    ViteMinifyPlugin(),
  ],
  build: {
    cssTarget: "firefox115",
    emptyOutDir: true,
    target: "esnext",
    // assetsInlineLimit: 400000, // inline fonts
  },
}));
