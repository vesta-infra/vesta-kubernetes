# Vesta • True Black UI redesign

Product requirements document · v1.0 · 18 December 2026 · Proposed for implementation

**Product decision** — Keep Vesta unmistakably black. Use amber to identify the primary action and selection. Give engineers a fast path from fleet status to an individual workload, its logs and its deployment controls.

The visual direction is agreed. The layouts, workflow changes and thresholds below are proposed implementation defaults based on the supplied screens. Confirm existing routes, permissions, status meanings and API capabilities against the codebase before wiring controls.

## 1. Release scope

The primary user is an engineer managing many Kubernetes applications across projects and environments. The reference fleet has 121 apps in eight projects. Optimise for three jobs.

| Job | Release target |
|---|---|
| Check the fleet | At 1440 × 900, see attention count, pod readiness, state breakdown and the first app rows without scrolling. |
| Investigate a service | From Dashboard, open a flagged app’s logs in at most two selections after the app is visible. |
| Deploy a known image | See app, project, environment and exact image together before submitting. Preserve entered data on a recoverable failure. |

**Ship together** — Shared shell and theme, Dashboard, Apps, app Overview, deployment drawer, states and responsive behaviour. Apply shared styles to existing secondary pages. Preserve all existing destinations, direct links, authorisation, audit events and supported workflows.

**Defer** — New monitoring infrastructure, service maps, AI tools, cost reporting, bulk mutations, rollback automation, new authentication flows and a light theme. Keep any equivalent features that already exist. Use the existing frontend stack and API client.

## 2. Visual specification

Use CloudGuard’s compact spacing, neutral surfaces and aligned tables. Borrow the clear page titles and defined sections from NetOps. Retain Vesta’s existing identity. No purple frame, blue cast, glow, decorative gradients, italic headings or welcome banner. Let differences in surface brightness and thin dividers establish depth.

### 2.1 Shared tokens

Implement once in the theme layer. Components consume semantic tokens.

```css
:root {
  color-scheme: dark;
  --canvas: #000000;
  --sidebar: #080808;
  --panel: #0D0D0D;
  --raised: #141414;
  --hover: #1A1A1A;
  --border: #242424;
  --control-edge: #666666;
  --text: #FAFAFA;
  --secondary: #A3A3A3;
  --muted: #858585;
  --accent: #FF9500;
  --on-accent: #000000;
  --success: #34D399;
  --warning: #FBBF24;
  --danger: #F87171;
  --info: #60A5FA;
  --focus: #FF9500;
  --radius-panel: 12px;
  --radius-control: 8px;
  --radius-badge: 6px;
  --gap: 16px;
}
```

- Leave the page canvas visible between sections. Use 1px panel borders. Reserve raised surfaces for menus, dialogs, table headers and selected navigation. Use the stronger control edge where boundaries identify an input.
- Use solid amber with black text for one primary action per active surface. Secondary actions use neutral fills and white text. On hover, lighten amber to #FFAA33. Use a 2px focus ring with 2px black offset.
- Use muted grey only on canvas or panel. Use secondary grey on raised or hover surfaces. Pair status colour with words and a distinct icon. Use subtle tinted badge backgrounds at 8% opacity. Verify the final composited contrast.
- Use Geist Sans with system sans fallback. Use Geist Mono with monospace fallback for image tags, DNS, logs and identifiers. Use tabular numerals for aligned data.

| Element | Size / line height | Weight |
|---|---|---|
| Page title | 26 / 34 px | 600 |
| Metric | 30 / 36 px | 600 |
| Section title | 16 / 24 px | 600 |
| Body and navigation | 14 / 20 px | 400 / 500 |
| Metadata and table headers | 13 / 18 px | 400 / 500 |
| Technical values | 13 / 20 px | 400 |

Use sentence case, 16px outline icons in controls and 18px in navigation. Use a 4px spacing scale. Default panel padding 20px, compact padding 16px, control height 36px, table row height 48px minimum. Allow rows to grow with text zoom. Use 120–160ms transitions for hover and focus. Respect reduced motion.

### 2.2 Shell and breakpoints

| Viewport | Layout |
|---|---|
| 1280px and up | Fixed 240px sidebar, collapsible to 64px. 56px top bar. Fluid content with 32px horizontal padding, 24px top padding and 16px gaps. |
| 1024–1279px | Default 64px rail with labelled tooltips. 24px padding. Dashboard table spans full width above activity. |
| 768–1023px | Navigation drawer. Two summary columns and 20px gutters. Stack detail sections. |
| Below 768px | 16px gutters, menu button, compact scope selector, full-screen deployment flow. Convert app rows to stacked summaries. At 390px show name, environment, status and readiness without sideways scrolling. |

Keep the sidebar order Dashboard, Projects, Apps, Secrets, Middlewares, Log Drains, Templates, Health. Anchor Settings and the account menu with Sign out at the bottom. Allow navigation to scroll on short screens. Show the current item with a raised fill, white label and 3px amber left marker. Persist desktop collapse preference per user.

The top bar contains breadcrumbs, project and environment selectors where supported, and app search with ⌘K or Ctrl+K. Search accessible apps by name or project, show environment and project for duplicate names, and open the selected result. Escape closes and restores focus. Hide the keyboard hint until the shortcut works.

Keep scope in the URL using existing conventions. Apply the same scope to all visible dashboard sections. If a dataset only supports fleet totals, label it “All projects” and keep it separate from scoped results. Changing project clears incompatible environment selections. A deployment always requires one explicit target.

## 3. Dashboard

**Reading order** — Dashboard title and refresh time, summary, app states, applications and recent activity. Put Refresh and View health in the title row. Reuse existing refresh behaviour. Show the timestamp of the last successful response.

### Summary

Four equal panels on desktop. Show a large value, short label and one useful supporting line. Avoid duplicate totals and decorative charts.

| Panel | Reference fixture | Selection |
|---|---|---|
| Needs attention | 0 · No apps need attention | Open the corresponding filtered app list |
| Pods ready | 88 / 88 · Ready / desired | Open Health in the same scope |
| Running apps | 76 / 121 · 8 projects | Open running apps |
| Restarts | 43 · use the source’s actual time window | Open Health with restart detail if available |

Below the panels, show a single thin segmented bar and labelled counts for Running 76, Sleeping 44 and Stopped 1. Include other nonzero states as they occur. A selected legend item opens the matching list. For small segments use the adjacent label as the interaction target. Never exaggerate segment width.

**Health rules**

- 76 divided by 121 is the running share, about 63%. It cannot establish health. Never label it “Healthy”. Treat expected sleep or intentional scale-to-zero as neutral. Flag an unexpected stop only when desired state or the backend supports that conclusion.
- Prefer the existing authoritative attention classification. Obtain matching app IDs or a matching filter for drill-down. If unavailable, use confirmed Failed, CrashLoop and Degraded states as a clearly labelled “Reported problems” subset. Never infer an all-clear from incomplete data.
- Count unique apps using the same identity and scope as Apps. If the API counts app-environment pairs, label them “Deployments” and keep denominators consistent. Mixed states require a backend summary or explicit per-environment breakdown.
- Readiness uses ready and desired pod counts from one snapshot. When desired is zero show “No pods requested”. Missing data shows “Unavailable”. For a restart counter without a known window, say “Reported count” and omit trends. Never infer a 24-hour delta.
- Running and ready describe different properties. Preserve both. If only part of the fleet reports, show coverage and mark the summary partial.

### Lower section

Use roughly two-thirds width for Applications and one-third for Recent activity. Show up to eight apps, affected apps first, then recently changed, then name. Each row includes app, environment, status, ready pods and a Logs link. View all preserves scope. Activity shows the last eight permitted events with action, target, actor, environment and relative time. Provide the exact timestamp and timezone on focus or hover. Never display secret values. Show “No recent activity” when empty.

## 4. Apps

Place the scoped count beside Apps and a single Create app button on the right. Keep the existing creation workflow. Below, place local search, project, environment, status and view controls. Reuse shell scope controls when visible to avoid duplicate selectors.

**Default table** — App name, Project, Environment, Status, Ready pods, Restarts, Last deployed, overflow menu. Left-align text and right-align numeric values. Keep name, environment and status visible at narrow widths. Move secondary values into expandable details. Show missing values as an em dash with an accessible explanation.

- Default alphabetical sorting with a stable ID tie-breaker. Allow sorting by name, restarts and last deployed. Unknown values sort last. Sorting and filtering operate across the full result set before pagination.
- Search names case-insensitively after 200ms. Combine filters with AND. Reset to page one on filter changes. Ignore late responses for superseded requests. Provide Clear filters and a useful no-results message.
- Default 25 rows, options 50 and 100. Preserve filters, page, sort and view in the URL. Back restores scroll and focus. Use existing server pagination when available. Never show a local page filter as a fleet-wide result.
- Keep a compact grid option for current users. Each card shows name, project, environment, status, readiness and last deploy. Keep long registry paths in details. Make full names accessible by keyboard and touch.
- App names link to Overview. Offer Logs and existing permitted actions in the menu. Never hide the only route to an action behind hover. Show Sleeping and Stopped as neutral when intentional.

## 5. App detail and deployment

Use the existing app route. The header shows Apps / project / app breadcrumb, app name, state badge, explicit environment, Deploy and an overflow menu. Keep Edit and Clone accessible. Separate Stop and Delete at the bottom of the menu. Preserve existing start or wake actions where available.

Keep Overview, Builds, Secrets, CronJobs, Logs, Terminal, Metrics, Files and Schedule accessible. Preserve tab URLs. Use a labelled More menu for overflow and indicate the active tab even when moved into More.

**Overview** — Use a two-column layout at desktop widths. Start with current image, last deployed time, desired and ready replicas, restart count and service URL if present. Show a short image tag with copy and expand controls for the full reference. Label internal-only services accurately when confirmed. Missing URL alone does not prove a service is internal.

Put service discovery, rate limiting and ordered middlewares in the main column. Put configuration, ports, autoscaling and environment-specific image details in the side column. Keep existing environment controls and configuration actions. Copy DNS values exactly. Collapse empty optional sections to a short line with a relevant setup action. Show CPU and memory history only if real time-series data exists, with units, range and gaps.

### Deployment drawer

1. Deploy opens a 480px right drawer with app, project, target environment, current image, image tag and reason. Reuse existing required fields and validation. Keep the underlying context visible on desktop.
2. Preselect the explicit active environment if authorised. Otherwise require selection. On target change, clear the chosen tag, reload available tags and invalidate prior review. Ignore late responses from the previous target.
3. If registry credentials are missing, display “Couldn’t load tags. Enter an image tag manually.” Keep manual entry available when supported. Offer a registry settings link only to authorised users.
4. Review shows the exact old and new image references and target together. Use a final button such as “Deploy to staging”. For production, require explicit confirmation naming the app and environment. Use configured environment metadata to identify production.
5. Disable repeated submission while pending. Distinguish request accepted, rollout in progress, succeeded and failed. If the API only acknowledges submission, say “Deployment requested” and link to existing status or logs. On an ambiguous timeout, check current state before offering retry.
6. Keep the form open on validation or server errors. Show inline recovery guidance. Confirm before discarding changes. Restore focus to Deploy on close. Never carry unsent inputs into another app.

Stop requires a confirmation showing the affected target. Delete requires typing the app name and showing the actual deletion scope. Preserve server permission checks and existing audit behaviour. If a mutation affects every environment, state that explicitly before confirmation.

## 6. Data, reliability and accessibility

Map these logical needs to existing endpoints before implementation. Field names below describe meaning only.

| Data | Needed values | Fallback |
|---|---|---|
| Fleet snapshot | Scope, captured time, totals by state, readiness, attention, restarts and window | Show independent unavailable states for missing metrics |
| App record | Stable ID, name, project, environments, state, desired state if known, image, timestamps, permitted actions | Preserve unknown states as text and disable unsupported actions |
| Activity | Event ID, actor, action, target, environment, timestamp | Hide unavailable metadata and show an independent retry on failure |
| Deployment | Authorised targets, registry lookup, manual tag capability, request outcome, rollout status if available | Reuse current deploy contract and expose only confirmed outcomes |

- Use skeletons for initial loads. Keep last successful same-scope data visible during refresh. On refresh failure show “Update failed” with timestamp and Retry. Clear previous data immediately on scope or account change. Never display cached data after permission loss.
- Empty fleet shows “No apps yet” with Create app when permitted. Distinguish filtered empty, forbidden, failed and offline states. Avoid a request per row for the app list.
- Target WCAG 2.2 AA. Verify 4.5:1 normal text, 3:1 large text and meaningful control boundaries. Provide visible keyboard focus, labelled icon controls, semantic table headers, announced sort and submission states, focus containment in dialogs and 44px touch targets on mobile.
- At 200% zoom, keep essential actions reachable. Provide equivalent text for charts. Avoid live announcements on every background refresh. Do not put secrets, terminal output or deployment reasons into URLs or analytics.

## 7. Delivery and sign-off

1. Inventory routes, actions, status mapping and available fields. Capture baseline screenshots. Resolve mismatches between dashboard totals and list results before shipping linked filters.
2. Implement tokens, shell, buttons, badges, table, menu, drawer and shared loading states. Review at 1440 × 900, 1024 × 768 and 390 × 844.
3. Implement Apps and Dashboard against a shared scoped data model. Add Overview and the deployment workflow. Regression-test all preserved tabs and direct links.
4. Release behind the existing feature flag mechanism if available. Test in staging with read-only and deploying accounts. Keep the previous UI available for rollback during validation.

### Acceptance tests

| ID | Scenario | Pass condition |
|---|---|---|
| V01 | Inspect theme and page screenshots | Canvas computes to #000000. Neutral surfaces have equal RGB channels. No decorative glow, italic titles or clipped controls. |
| V02 | Load the reference fleet | 76 + 44 + 1 = 121. Readiness shows 88/88. No “63% healthy” label. Selecting Sleeping returns 44 matching apps. |
| V03 | Change one running app to Failed and mark it for attention | Total stays 121. Running becomes 75. Attention becomes 1. The affected app appears first and Logs opens the correct target. |
| V04 | Remove readiness data, then set desired pods to zero | Missing and zero states remain distinct. Neither displays 100% ready. |
| V05 | Search a 1,000-app fixture and navigate back from detail | A match originally beyond page one is found. Filters, sort, page and focus survive navigation. |
| V06 | Switch rapidly between two projects with identical app names | Late responses never replace the selected project’s data. The correct stable ID opens. |
| V07 | Fail registry lookup and submit a permitted manual tag twice rapidly | Manual input works. One request is sent. An accepted request never displays premature success. |
| V08 | Change deployment target during tag lookup | Previous tags and review are cleared. Final confirmation names the new target and image. |
| V09 | Force a dashboard refresh failure | Same-scope data stays visible with a stale warning. Retry restores fresh state. |
| V10 | Use keyboard only, then a narrow viewport and 200% zoom | Navigation, search, menus, tabs, logs and deployment remain reachable. Dialog focus returns correctly. |
| V11 | Test read-only access and destructive actions | Unauthorised mutations stay unavailable. Stop and Delete show the actual scope and require confirmation. |
| V12 | Open existing deep links and secondary pages | No lost routes or actions. Long image paths and DNS values remain readable and copy exactly. |

**Release gate** — Pass V01–V12, verify the source of every displayed metric, and review before-and-after screenshots of the three core screens. Document unsupported optional data explicitly. Keep synthetic fixtures confined to tests and previews.
