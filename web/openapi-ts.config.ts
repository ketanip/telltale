import { defineConfig } from "@hey-api/openapi-ts"

// Generates the typed SDK and TanStack Query hooks in src/api from openapi.json (D22).
// `make gen` rebuilds openapi.json from the Go code first. Never edit src/api by hand.
export default defineConfig({
  input: "./openapi.json",
  output: { path: "src/api", clean: true },
  plugins: [
    "@hey-api/typescript",
    { name: "@hey-api/sdk", operations: { strategy: "flat" } },
    "@hey-api/client-fetch",
    "@tanstack/react-query",
  ],
})
