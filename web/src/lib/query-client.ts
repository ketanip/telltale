import { MutationCache, QueryCache, QueryClient } from "@tanstack/react-query"

import { toast } from "@/components/ui/toast"
import { asProblem, problemMessage } from "@/lib/problem"

// Codes the UI handles itself (a redirect, the re-authentication dialog or an inline message), so no toast.
const quiet = new Set([
  "reauth_required",
  "password_change",
  "2fa_setup",
  "unauthenticated",
])

declare module "@tanstack/react-query" {
  interface Register {
    mutationMeta: { silent?: boolean }
    queryMeta: { silent?: boolean }
  }
}

function notify(err: unknown, silent?: boolean) {
  if (silent) return
  const p = asProblem(err)
  if (p?.code && quiet.has(p.code)) return
  if (p?.status === 401) return
  toast.add({
    type: "error",
    title: p?.title ?? "Request failed",
    description: problemMessage(err),
  })
}

export const queryClient = new QueryClient({
  queryCache: new QueryCache({
    onError: (err, q) => notify(err, q.meta?.silent),
  }),
  mutationCache: new MutationCache({
    onError: (err, _v, _c, m) => notify(err, m.meta?.silent),
  }),
  defaultOptions: {
    queries: {
      staleTime: 10_000,
      refetchOnWindowFocus: false,
      retry: (count, err) => {
        const status = asProblem(err)?.status ?? 0
        return status >= 500 || status === 0 ? count < 2 : false
      },
    },
  },
})
