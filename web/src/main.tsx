import { StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider } from "@tanstack/react-router"

import "./index.css"
import { ReauthHost } from "@/components/app/reauth-host"
import { ThemeProvider } from "@/components/theme-provider.tsx"
import { Toaster } from "@/components/ui/toast"
import { configureApiClient, setUnauthenticatedHandler } from "@/lib/api-client"
import { BrandingEffects } from "@/lib/branding"
import { queryClient } from "@/lib/query-client"
import { makeRouter } from "@/router"

configureApiClient()
const router = makeRouter(queryClient)

// A 401 anywhere (session expired or signed out elsewhere): forget the cache and go to sign-in.
setUnauthenticatedHandler(() => {
  queryClient.clear()
  if (!router.state.location.pathname.startsWith("/sign-in")) {
    void router.navigate({
      to: "/sign-in",
      search: { redirect: router.state.location.href },
    })
  }
})

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <Toaster>
          <BrandingEffects />
          <RouterProvider router={router} />
          <ReauthHost />
        </Toaster>
      </QueryClientProvider>
    </ThemeProvider>
  </StrictMode>
)
