import { useQuery } from "@tanstack/react-query"

import { getOrgOptions } from "@/api/@tanstack/react-query.gen"
import { useIsAdmin } from "@/lib/auth"

// A one-line summary of the retention settings (admins only; the API answers 403 to members).
export function Org() {
  const isAdmin = useIsAdmin()
  const q = useQuery({
    ...getOrgOptions(),
    enabled: isAdmin,
    meta: { silent: true },
  })
  if (!q.data) return null
  return (
    <p className="text-xs text-muted-foreground">
      Retention: {q.data.event_retention_days} days of events, issues kept
      forever. Activity log:{" "}
      {q.data.activity_retention_days
        ? `${q.data.activity_retention_days} days`
        : "kept forever"}
      .
    </p>
  )
}
