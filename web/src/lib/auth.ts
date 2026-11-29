import { useQuery, useQueryClient } from "@tanstack/react-query"

import { whoamiOptions } from "@/api/@tanstack/react-query.gen"

export const whoamiQuery = () => ({
  ...whoamiOptions(),
  staleTime: 60_000,
  retry: false,
  meta: { silent: true },
})

/** The signed-in person (restricted sessions included). Only call below the session guard. */
export function useWhoami() {
  const q = useQuery(whoamiQuery())
  return q.data
}

export function useIsAdmin() {
  return useWhoami()?.user?.role === "admin"
}

export function useResetSession() {
  const qc = useQueryClient()
  return () => qc.clear()
}

export function initials(name: string) {
  return (
    name
      .split(/[\s._-]+/)
      .filter(Boolean)
      .map((w) => w[0])
      .join("")
      .slice(0, 2)
      .toUpperCase() || "?"
  )
}
