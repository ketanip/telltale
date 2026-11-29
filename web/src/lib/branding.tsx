import * as React from "react"
import { useQuery } from "@tanstack/react-query"

import type { PublicBranding } from "@/api"
import { getPublicBrandingOptions } from "@/api/@tanstack/react-query.gen"
import { useTheme } from "@/components/theme-provider"

// Branding (D24/D25): app name, logos and colours come from the API and become CSS variables, so a
// re-branded install looks right on the sign-in page before anyone is signed in.

const fallback: PublicBranding = {
  app_name: "Telltale",
  assets: [],
  colours: {},
}

function readable(hex: string) {
  const n = parseInt(hex.slice(1), 16)
  const lin = (c: number) => {
    const s = c / 255
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4
  }
  const L =
    0.2126 * lin((n >> 16) & 255) +
    0.7152 * lin((n >> 8) & 255) +
    0.0722 * lin(n & 255)
  return L > 0.4 ? "#1c1917" : "#ffffff"
}

const isHex = (v?: string): v is string => !!v && /^#[0-9a-fA-F]{6}$/.test(v)

export function brandingCss(b: PublicBranding): string {
  const c = b.colours
  const block = (primary?: string, accent?: string) =>
    [
      isHex(primary) &&
        `--primary:${primary};--primary-foreground:${readable(primary)};--ring:${primary};--sidebar-primary:${primary};--sidebar-primary-foreground:${readable(primary)};`,
      isHex(accent) &&
        `--accent:${accent};--accent-foreground:${readable(accent)};`,
    ]
      .filter(Boolean)
      .join("")
  const light = block(c.primary_light, c.accent_light)
  const dark = block(c.primary_dark, c.accent_dark)
  return `:root{${light}}.dark{${dark}}`
}

export function useBranding() {
  const q = useQuery({
    ...getPublicBrandingOptions(),
    staleTime: 5 * 60_000,
    meta: { silent: true },
  })
  return q.data ?? fallback
}

/** Logo URL for the current theme (falls back to the other theme's logo), or undefined. */
export function useLogo() {
  const b = useBranding()
  const { theme } = useTheme()
  const dark =
    theme === "dark" ||
    (theme === "system" &&
      window.matchMedia("(prefers-color-scheme: dark)").matches)
  const find = (k: string) => b.assets?.find((a) => a.kind === k)?.url
  return dark
    ? (find("logo_dark") ?? find("logo_light"))
    : (find("logo_light") ?? find("logo_dark"))
}

/** Applies colours, document title and favicon. Mount once near the root. */
export function BrandingEffects() {
  const b = useBranding()
  React.useEffect(() => {
    let el = document.getElementById("branding-vars") as HTMLStyleElement | null
    if (!el) {
      el = document.createElement("style")
      el.id = "branding-vars"
      document.head.appendChild(el)
    }
    el.textContent = brandingCss(b)
  }, [b])
  React.useEffect(() => {
    document.title = b.app_name
    const icon = b.assets?.find((a) => a.kind === "favicon")?.url
    if (icon) {
      let link = document.querySelector<HTMLLinkElement>("link[rel~='icon']")
      if (!link) {
        link = document.createElement("link")
        link.rel = "icon"
        document.head.appendChild(link)
      }
      link.href = icon
    }
  }, [b])
  return null
}

export function BrandMark({ className }: { className?: string }) {
  const logo = useLogo()
  const b = useBranding()
  if (logo) {
    return <img src={logo} alt={b.app_name} className={className ?? "size-8"} />
  }
  return null
}
