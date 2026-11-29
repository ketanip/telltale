// Re-authentication ("sudo", docs/guides/api.md): when the API answers 403 reauth_required, the response
// interceptor (api-client.ts) calls requestReauth(); <ReauthHost/> shows the dialog and settles the promise.
type Waiter = (confirmed: boolean) => void

let pending: Promise<boolean> | null = null
let settle: Waiter | null = null
const listeners = new Set<() => void>()

export function requestReauth(): Promise<boolean> {
  if (!pending) {
    pending = new Promise<boolean>((resolve) => {
      settle = (ok) => {
        pending = null
        settle = null
        resolve(ok)
        listeners.forEach((l) => l())
      }
    })
    listeners.forEach((l) => l())
  }
  return pending
}

export function resolveReauth(confirmed: boolean) {
  settle?.(confirmed)
}

export function subscribeReauth(l: () => void) {
  listeners.add(l)
  return () => listeners.delete(l)
}

export const reauthPending = () => pending !== null
