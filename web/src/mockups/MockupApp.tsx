import * as React from "react"

import { AccountScreen } from "@/mockups/screens/Account"
import { ActivityScreen } from "@/mockups/screens/Activity"
import { AlertsScreen } from "@/mockups/screens/Alerts"
import {
  ChangePasswordScreen,
  SignInScreen,
  TwoFactorScreen,
} from "@/mockups/screens/Auth"
import { ChannelsScreen } from "@/mockups/screens/Channels"
import { ComplianceScreen } from "@/mockups/screens/Compliance"
import { ConnectScreen } from "@/mockups/screens/Connect"
import { IssueDetailScreen } from "@/mockups/screens/IssueDetail"
import { IssuesScreen } from "@/mockups/screens/Issues"
import { MembersScreen } from "@/mockups/screens/Members"
import { MonitorsScreen } from "@/mockups/screens/Monitors"
import { OrgSettingsScreen } from "@/mockups/screens/OrgSettings"
import { ProjectsScreen } from "@/mockups/screens/Projects"
import { ReleasesScreen } from "@/mockups/screens/Releases"
import { SettingsScreen } from "@/mockups/screens/Settings"
import { TokensScreen } from "@/mockups/screens/Tokens"
import { WelcomeScreen } from "@/mockups/screens/Welcome"
import { parseRoute, Shell } from "@/mockups/Shell"

// UI mockups with made-up data. Screens move to real routes and the generated API client
// as each module is built.
function useHashRoute() {
  const [hash, setHash] = React.useState(window.location.hash)
  React.useEffect(() => {
    const onChange = () => {
      setHash(window.location.hash)
      window.scrollTo(0, 0)
    }
    window.addEventListener("hashchange", onChange)
    return () => window.removeEventListener("hashchange", onChange)
  }, [])
  return parseRoute(hash)
}

export function MockupApp() {
  const route = useHashRoute()
  // Sign-in screens are full-page, without the app shell.
  if (route.screen === "signin") {
    return route.param === "2fa" ? <TwoFactorScreen /> : <SignInScreen />
  }
  if (route.screen === "change-password") return <ChangePasswordScreen />
  const screen = (() => {
    switch (route.screen) {
      case "issue":
        return <IssueDetailScreen id={route.param} />
      case "releases":
        return <ReleasesScreen />
      case "monitors":
        return <MonitorsScreen />
      case "alerts":
        return <AlertsScreen />
      case "channels":
        return <ChannelsScreen />
      case "projects":
        return <ProjectsScreen />
      case "org":
        return <OrgSettingsScreen />
      case "members":
        return <MembersScreen />
      case "compliance":
        return <ComplianceScreen />
      case "account":
        return <AccountScreen />
      case "tokens":
        return <TokensScreen />
      case "agents":
        return <ConnectScreen />
      case "activity":
        return <ActivityScreen />
      case "welcome":
        return <WelcomeScreen />
      case "settings":
        return <SettingsScreen />
      default:
        return <IssuesScreen />
    }
  })()
  return <Shell route={route}>{screen}</Shell>
}

