import { writeFileSync } from "node:fs"
import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

// The Go server (make run, :7419) answers the API; the dev server proxies to it.
const backend = "http://localhost:7419"

// https://vite.dev/config/
export default defineConfig({
  plugins: [
    react(),
    tailwindcss(),
    {
      // Vite empties dist/ before a build; web/embed.go needs dist/.gitkeep to compile on a fresh checkout.
      name: "keep-dist-placeholder",
      closeBundle() {
        writeFileSync(resolve(import.meta.dirname, "dist/.gitkeep"), "")
      },
    },
  ],
  resolve: {
    alias: {
      "@": resolve(import.meta.dirname, "./src"),
    },
  },
  server: {
    proxy: {
      "/api": backend,
      "/openapi.json": backend,
    },
  },
  experimental: {
    // Telltale can be served below a path prefix (telltale.yml url). index.html gets its asset URLs
    // rewritten by the Go SPA handler; URLs built inside JS (lazy chunks) resolve against the prefix at
    // runtime, CSS ones (fonts) are relative to the stylesheet.
    renderBuiltUrl(filename, { hostType }) {
      if (hostType === "js") {
        return {
          runtime: `(window.__TELLTALE_BASE__||"/")+${JSON.stringify(filename)}`,
        }
      }
      return { relative: true }
    },
  },
})
