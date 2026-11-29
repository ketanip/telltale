// Made-up data for the UI mockups. No real users, projects or errors.

export type IssueStatus = "unresolved" | "resolved" | "ignored" | "regressed"
export type Level = "error" | "warning" | "fatal"

export interface Issue {
  id: string
  title: string
  culprit: string
  level: Level
  status: IssueStatus
  project: string
  events: number
  users: number
  firstSeen: string
  lastSeen: string
  release: string
  assignee?: string
  trend: number[] // events per hour, last 24h
}

const t = (seed: number, spike = false) =>
  Array.from({ length: 24 }, (_, i) => {
    const base = Math.round(4 + 6 * Math.abs(Math.sin(seed + i / 3)))
    return spike && i > 19 ? base * 6 : base
  })

export const projects = [
  {
    slug: "web-shop",
    platform: "javascript-react",
    issues: 18,
    events24h: 4210,
  },
  {
    slug: "checkout-api",
    platform: "python-fastapi",
    issues: 9,
    events24h: 1832,
  },
  { slug: "worker-jobs", platform: "python", issues: 4, events24h: 211 },
  {
    slug: "admin-panel",
    platform: "javascript-react",
    issues: 2,
    events24h: 37,
  },
]

export const issues: Issue[] = [
  {
    id: "WEB-SHOP-142",
    title: "TypeError: Cannot read properties of undefined (reading 'price')",
    culprit: "CartSummary in src/cart/CartSummary.tsx",
    level: "error",
    status: "regressed",
    project: "web-shop",
    events: 1284,
    users: 312,
    firstSeen: "3 days ago",
    lastSeen: "2 min ago",
    release: "web-shop@2.14.0",
    assignee: "AK",
    trend: t(1, true),
  },
  {
    id: "CHECKOUT-API-57",
    title:
      'IntegrityError: duplicate key value violates unique constraint "orders_ref_key"',
    culprit: "create_order in app/orders/service.py",
    level: "error",
    status: "unresolved",
    project: "checkout-api",
    events: 342,
    users: 88,
    firstSeen: "6 hours ago",
    lastSeen: "9 min ago",
    release: "checkout-api@1.31.2",
    trend: t(2),
  },
  {
    id: "WEB-SHOP-139",
    title: "ChunkLoadError: Loading chunk 41 failed",
    culprit: "webpack/runtime/load script",
    level: "warning",
    status: "unresolved",
    project: "web-shop",
    events: 910,
    users: 401,
    firstSeen: "2 weeks ago",
    lastSeen: "14 min ago",
    release: "web-shop@2.14.0",
    assignee: "RS",
    trend: t(3),
  },
  {
    id: "WORKER-JOBS-12",
    title: "TimeoutError: payment provider did not respond in 30s",
    culprit: "sync_settlements in jobs/settlements.py",
    level: "fatal",
    status: "unresolved",
    project: "worker-jobs",
    events: 41,
    users: 0,
    firstSeen: "1 day ago",
    lastSeen: "1 hour ago",
    release: "worker-jobs@0.9.4",
    trend: t(4),
  },
  {
    id: "CHECKOUT-API-55",
    title: "KeyError: 'shipping_zone'",
    culprit: "quote_shipping in app/shipping/rates.py",
    level: "error",
    status: "resolved",
    project: "checkout-api",
    events: 77,
    users: 23,
    firstSeen: "5 days ago",
    lastSeen: "2 days ago",
    release: "checkout-api@1.31.0",
    trend: t(5),
  },
  {
    id: "ADMIN-PANEL-8",
    title: "ResizeObserver loop completed with undelivered notifications",
    culprit: "<unknown>",
    level: "warning",
    status: "ignored",
    project: "admin-panel",
    events: 2210,
    users: 6,
    firstSeen: "1 month ago",
    lastSeen: "3 hours ago",
    release: "admin-panel@1.2.0",
    trend: t(6),
  },
]

export const stackFrames = [
  {
    file: "src/cart/CartSummary.tsx",
    fn: "CartSummary",
    line: 48,
    col: 31,
    inApp: true,
    context: [
      [46, "  const items = useCartItems()"],
      [47, "  const discount = useDiscount(cart.code)"],
      [
        48,
        "  const subtotal = items.reduce((s, i) => s + i.product.price * i.qty, 0)",
      ],
      [49, "  const total = Math.max(0, subtotal - discount)"],
      [50, '  return <SummaryRow label="Total" value={formatMoney(total)} />'],
    ] as [number, string][],
  },
  {
    file: "src/cart/CartPage.tsx",
    fn: "CartPage",
    line: 22,
    col: 9,
    inApp: true,
    context: [] as [number, string][],
  },
  {
    file: "node_modules/react-dom/cjs/react-dom.production.js",
    fn: "renderWithHooks",
    line: 5127,
    col: 18,
    inApp: false,
    context: [] as [number, string][],
  },
]

export const breadcrumbs = [
  {
    time: "10:41:02",
    category: "navigation",
    message: "/products/garden-chair → /cart",
    level: "info",
  },
  {
    time: "10:41:03",
    category: "xhr",
    message: "GET /api/cart → 200 (84 ms)",
    level: "info",
  },
  {
    time: "10:41:03",
    category: "xhr",
    message: "GET /api/discount?code=WINTER → 404 (31 ms)",
    level: "warning",
  },
  {
    time: "10:41:04",
    category: "ui.click",
    message: "button#apply-discount",
    level: "info",
  },
  {
    time: "10:41:04",
    category: "exception",
    message: "TypeError: Cannot read properties of undefined (reading 'price')",
    level: "error",
  },
]

export const tags = [
  {
    key: "browser",
    values: [
      ["Chrome 131", 61],
      ["Safari 18", 27],
      ["Firefox 133", 12],
    ],
  },
  {
    key: "os",
    values: [
      ["Windows", 48],
      ["macOS", 31],
      ["iOS", 21],
    ],
  },
  { key: "environment", values: [["production", 100]] },
  {
    key: "release",
    values: [
      ["web-shop@2.14.0", 94],
      ["web-shop@2.13.1", 6],
    ],
  },
] as { key: string; values: [string, number][] }[]

export const activity = [
  {
    who: "Telltale",
    what: "marked this issue as regressed (seen again in web-shop@2.14.0)",
    when: "3 days ago",
  },
  { who: "AK", what: "was assigned by RS", when: "3 days ago" },
  {
    who: "RS",
    what: "commented: “Started after the discount refactor. Looks like items without a product.”",
    when: "2 days ago",
  },
  {
    who: "Telltale",
    what: "sent an alert to #shop-alerts (Slack) and the on-call Telegram group",
    when: "2 days ago",
  },
]

export type MonitorKind = "cron" | "heartbeat" | "uptime"
export type MonitorStatus = "ok" | "failed" | "missed" | "down" | "paused"

export const monitors: {
  name: string
  kind: MonitorKind
  schedule: string
  status: MonitorStatus
  last: string
  next: string
  history: MonitorStatus[]
}[] = [
  {
    name: "nightly-settlements",
    kind: "cron",
    schedule: "0 2 * * *",
    status: "failed",
    last: "8 h ago",
    next: "in 16 h",
    history: [
      "ok",
      "ok",
      "ok",
      "ok",
      "missed",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "failed",
    ],
  },
  {
    name: "sitemap-rebuild",
    kind: "cron",
    schedule: "*/30 * * * *",
    status: "ok",
    last: "4 min ago",
    next: "in 26 min",
    history: Array(12).fill("ok"),
  },
  {
    name: "db-backup.sh",
    kind: "heartbeat",
    schedule: "every 24 h, grace 1 h",
    status: "missed",
    last: "26 h ago",
    next: "overdue",
    history: [
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "missed",
    ],
  },
  {
    name: "https://shop.example.com",
    kind: "uptime",
    schedule: "every 60 s",
    status: "ok",
    last: "12 s ago",
    next: "in 48 s",
    history: [
      "ok",
      "ok",
      "ok",
      "down",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
    ],
  },
  {
    name: "https://api.example.com/healthz",
    kind: "uptime",
    schedule: "every 30 s",
    status: "down",
    last: "5 s ago",
    next: "in 25 s",
    history: [
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "ok",
      "down",
      "down",
      "down",
    ],
  },
]

export const alertRules = [
  {
    name: "New issue in production",
    when: "A new issue is created",
    filter: "environment = production",
    to: ["Slack #shop-alerts"],
    enabled: true,
    fired: "2 h ago",
  },
  {
    name: "Regression",
    when: "A resolved issue happens again",
    filter: "any environment",
    to: ["Slack #shop-alerts", "Email: dev team"],
    enabled: true,
    fired: "3 days ago",
  },
  {
    name: "Spike",
    when: "An issue has more than 100 events in 5 minutes",
    filter: "project = web-shop",
    to: ["Telegram: on-call"],
    enabled: true,
    fired: "3 days ago",
  },
  {
    name: "Cron job failed or missed",
    when: "Any monitor fails, misses or goes down",
    filter: "all monitors",
    to: ["Telegram: on-call", "Webhook: incident bot"],
    enabled: true,
    fired: "8 h ago",
  },
  {
    name: "Weekly digest",
    when: "Every Monday 09:00",
    filter: "all projects",
    to: ["Email: dev team"],
    enabled: false,
    fired: "never",
  },
]

export type ChannelKind = "slack" | "email" | "webhook" | "telegram"

export const channels: {
  name: string
  kind: ChannelKind
  target: string
  status: "ok" | "failing"
  lastSent: string
}[] = [
  {
    name: "#shop-alerts",
    kind: "slack",
    target: "Slack workspace · #shop-alerts",
    status: "ok",
    lastSent: "2 h ago",
  },
  {
    name: "dev team",
    kind: "email",
    target: "3 recipients",
    status: "ok",
    lastSent: "3 days ago",
  },
  {
    name: "on-call",
    kind: "telegram",
    target: "Group chat · bot @telltale_alerts_bot",
    status: "ok",
    lastSent: "8 h ago",
  },
  {
    name: "incident bot",
    kind: "webhook",
    target: "https://hooks.example.com/telltale · HMAC signed",
    status: "failing",
    lastSent: "8 h ago (503)",
  },
]

export const releases = [
  {
    version: "web-shop@2.14.0",
    date: "3 days ago",
    crashFree: 97.8,
    adoption: 82,
    newIssues: 3,
    sessions: 41210,
  },
  {
    version: "web-shop@2.13.1",
    date: "9 days ago",
    crashFree: 99.6,
    adoption: 15,
    newIssues: 0,
    sessions: 120440,
  },
  {
    version: "web-shop@2.13.0",
    date: "2 weeks ago",
    crashFree: 99.2,
    adoption: 3,
    newIssues: 1,
    sessions: 88012,
  },
]

export const crashFreeSeries = Array.from({ length: 14 }, (_, i) => ({
  day: `D-${13 - i}`,
  r2131: i < 11 ? 99.4 + (i % 3) * 0.1 : 99.6,
  r2140: i < 11 ? null : [99.1, 98.0, 97.8][i - 11],
}))

export type ActorType = "user" | "agent" | "system"
export type Via = "ui" | "api" | "cli" | "mcp" | "system"

export const people = ["Alex Kim", "Riya Shah", "Sam Park"]
export const agentNames = ["claude-fixer", "claude-triage"]

export const activityLog: {
  time: string
  actor: string
  type: ActorType
  via: Via
  action: string
  target: string
  detail?: string
  project: string
}[] = [
  {
    time: "14:32",
    actor: "claude-fixer",
    type: "agent",
    via: "mcp",
    action: "issue.resolve.proposed",
    target: "WEB-SHOP-142",
    detail: "proposed resolve in next release",
    project: "web-shop",
  },
  {
    time: "14:12",
    actor: "claude-fixer",
    type: "agent",
    via: "mcp",
    action: "issue.claimed",
    target: "WEB-SHOP-142",
    detail: "claimed with a 30 min lease",
    project: "web-shop",
  },
  {
    time: "13:58",
    actor: "claude-triage",
    type: "agent",
    via: "mcp",
    action: "issue.commented",
    target: "CHECKOUT-API-57",
    detail: "commented: likely a retry race on order ref",
    project: "checkout-api",
  },
  {
    time: "13:41",
    actor: "Alex Kim",
    type: "user",
    via: "ui",
    action: "issue.resolve.approved",
    target: "WEB-SHOP-139",
    detail: "approved resolve proposed by claude-fixer",
    project: "web-shop",
  },
  {
    time: "13:10",
    actor: "Alex Kim",
    type: "user",
    via: "ui",
    action: "token.created",
    target: "claude-fixer (agent token)",
    detail: "trust level: approval required",
    project: "-",
  },
  {
    time: "12:47",
    actor: "Riya Shah",
    type: "user",
    via: "ui",
    action: "issue.assigned",
    target: "WEB-SHOP-139",
    detail: "assigned to Riya Shah",
    project: "web-shop",
  },
  {
    time: "11:20",
    actor: "Alex Kim",
    type: "user",
    via: "ui",
    action: "org.renamed",
    target: "Example Org",
    detail: "renamed from Example Co",
    project: "-",
  },
  {
    time: "10:05",
    actor: "Sam Park",
    type: "user",
    via: "ui",
    action: "channel.added",
    target: "#shop-alerts (Slack)",
    project: "web-shop",
  },
  {
    time: "09:30",
    actor: "Riya Shah",
    type: "user",
    via: "cli",
    action: "release.created",
    target: "web-shop@2.14.0",
    project: "web-shop",
  },
  {
    time: "03:10",
    actor: "Telltale",
    type: "system",
    via: "system",
    action: "backup.verified",
    target: "litestream replica",
    detail: "integrity ok",
    project: "-",
  },
  {
    time: "02:00",
    actor: "Telltale",
    type: "system",
    via: "system",
    action: "issue.regressed",
    target: "WEB-SHOP-142",
    detail: "seen again in web-shop@2.14.0",
    project: "web-shop",
  },
  {
    time: "01:15",
    actor: "ci-sourcemaps",
    type: "user",
    via: "api",
    action: "sourcemap.uploaded",
    target: "web-shop@2.14.0",
    project: "web-shop",
  },
]

export const apiTokens = [
  {
    name: "ci-sourcemaps",
    prefix: "tt_api_8f3a…",
    scopes: ["sourcemaps:write", "releases:write"],
    used: "today",
    by: "Alex Kim",
  },
  {
    name: "restish-laptop",
    prefix: "tt_api_c21d…",
    scopes: ["admin"],
    used: "3 days ago",
    by: "Alex Kim",
  },
  {
    name: "grafana-export",
    prefix: "tt_api_4be0…",
    scopes: ["issues:read", "events:read"],
    used: "1 h ago",
    by: "Riya Shah",
  },
]

export type TrustLevel = "read-only" | "approval" | "full"

export const agentTokens: {
  name: string
  prefix: string
  trust: TrustLevel
  scopes: string[]
  used: number
  budget: number
  rate: string
  lastUsed: string
  by: string
}[] = [
  {
    name: "claude-fixer",
    prefix: "tt_agent_91ac…",
    trust: "approval",
    scopes: ["issues:read", "issues:write", "notes:write"],
    used: 41,
    budget: 500,
    rate: "60 req/min",
    lastUsed: "2 min ago",
    by: "Alex Kim",
  },
  {
    name: "claude-triage",
    prefix: "tt_agent_07de…",
    trust: "full",
    scopes: ["issues:read", "issues:write", "comments:write"],
    used: 133,
    budget: 1000,
    rate: "120 req/min",
    lastUsed: "17 min ago",
    by: "Alex Kim",
  },
  {
    name: "weekly-reporter",
    prefix: "tt_agent_5b2f…",
    trust: "read-only",
    scopes: ["issues:read", "events:read"],
    used: 3,
    budget: 100,
    rate: "30 req/min",
    lastUsed: "2 days ago",
    by: "Riya Shah",
  },
]
