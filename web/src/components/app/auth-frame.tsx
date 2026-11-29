import * as React from "react"
import { ActivityIcon } from "lucide-react"

import { useBranding, useLogo } from "@/lib/branding"

export function BrandLogo({ className = "size-9" }: { className?: string }) {
  const logo = useLogo()
  const b = useBranding()
  return logo ? (
    <img
      src={logo}
      alt={b.app_name}
      className={`${className} object-contain`}
    />
  ) : (
    <div
      className={`${className} flex items-center justify-center bg-primary text-primary-foreground`}
    >
      <ActivityIcon className="size-1/2" />
    </div>
  )
}

export function AuthFrame({ children }: { children: React.ReactNode }) {
  const b = useBranding()
  return (
    <div className="flex min-h-svh flex-col items-center justify-center gap-6 bg-muted/40 p-6">
      <div className="flex items-center gap-2">
        <BrandLogo />
        <div className="text-lg leading-tight font-semibold">{b.app_name}</div>
      </div>
      <div className="w-full max-w-sm">{children}</div>
    </div>
  )
}
