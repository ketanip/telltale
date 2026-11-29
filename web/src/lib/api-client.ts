import { client } from "@/api/client.gen"
import { requestReauth } from "@/lib/reauth"

// The one place the generated client is configured (D22): same origin, session cookie, and the two
// cross-cutting behaviours every call needs.
//
//  1. Base URL: the server's path prefix (index.html sets window.__TELLTALE_BASE__; "/" at the root).
//  2. 403 reauth_required: ask for the password in a dialog, then repeat the request once.
//  3. 401 on anything but sign-in/whoami: tell the app the session is gone (onUnauthenticated).

declare global {
  interface Window {
    __TELLTALE_BASE__?: string
  }
}

/** Path prefix without a trailing slash: "" at the root, "/telltale" below a prefix. */
export const basePath = (window.__TELLTALE_BASE__ ?? "/").replace(/\/+$/, "")

let onUnauthenticated: () => void = () => {}
export function setUnauthenticatedHandler(fn: () => void) {
  onUnauthenticated = fn
}

const copies = new WeakMap<Request, Request>()
const retried = new WeakSet<Request>()

export function configureApiClient() {
  client.setConfig({ baseUrl: basePath, credentials: "include" })

  client.interceptors.request.use((request) => {
    // Keep a copy: a Request body can be sent once, a retry needs a fresh one.
    copies.set(request, request.clone())
    return request
  })

  client.interceptors.response.use(async (response, request, options) => {
    if (response.status === 401) {
      const path = new URL(request.url).pathname
      if (!/\/auth\/(sign-in|whoami)/.test(path)) onUnauthenticated()
      return response
    }
    if (response.status === 403 && !retried.has(request)) {
      const problem = await response
        .clone()
        .json()
        .catch(() => null)
      if (problem?.code === "reauth_required") {
        const ok = await requestReauth()
        const copy = copies.get(request)
        if (ok && copy) {
          retried.add(copy)
          return options.fetch!(copy)
        }
      }
    }
    return response
  })
}
