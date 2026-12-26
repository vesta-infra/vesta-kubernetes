# Vesta Kubernetes

A self-hosted, open-source Platform-as-a-Service (PaaS) for Kubernetes. Deploy applications via git push, API call, or pre-built image -- without writing Kubernetes manifests.

## Architecture

Vesta consists of four components:

| Component | Language | Description |
|-----------|----------|-------------|
| **Operator** | Go (Kubebuilder) | Watches CRDs and reconciles Deployments, Services, Ingress, HPA, Secrets |
| **API Server** | Go (Gin) | REST API for projects, apps, deployments, secrets, auth, notifications |
| **Web UI** | React + TypeScript + Tailwind | Dashboard for managing the platform |
| **CLI** | Go (Cobra) | Command-line tool for all operations |

## Key Features

- **Zero-manifest deploys** -- deploy from a pre-built image, git push, or API call
- **Projects & environments** -- organize apps into projects with per-environment config (staging, production, etc.)
- **Per-environment pod sizes** -- choose resource presets (small/medium/large/xlarge) per app per environment
- **Health checks** -- configurable HTTP, TCP, or exec liveness & readiness probes
- **Autoscaling** -- CPU, memory, and custom metric-based HPA with configurable behavior
- **Config from git** -- describe apps in YAML, see what differs, and sync by hand or automatically
- **Secrets management** -- Opaque, Docker registry, and TLS secrets with per-app bindings
- **Secrets from Vault or OpenBao** -- shared secrets can read their values from a store you connect, and apps restart when one changes
- **Project transfer** -- move a whole project to another Vesta instance in an encrypted bundle only that instance can open
- **One-command install and upgrade** -- installer script, `vesta install`, or a single `helm install`; CRDs upgrade themselves
- **Two-factor authentication** -- passkeys and authenticator apps, single-use recovery codes, and an optional policy requiring 2FA for admins
- **Private registries** -- ImagePullSecrets at project, app, and environment levels
- **Notifications** -- Slack, Discord, Google Chat, webhooks (HMAC-SHA256), and email (SMTP)
- **Forgot password** -- email-based password reset, sent from the mail server under Settings -> Notifications
- **Ingress** -- automatic ingress with optional TLS, from certificate providers you manage in the UI
- **SSL providers** -- create Let's Encrypt, ZeroSSL, Buypass, Google Trust Services, custom ACME, private-CA or self-signed issuers from Settings, with HTTP-01 or DNS-01 validation, and pick one per app or per environment

## Installation

Four ways in, in rough order of how quickly they get you to a running Vesta.

### 1. One command

```bash
curl -fsSL https://getvesta.sh/install.sh | sh
```

Checks prerequisites, installs Vesta with a bundled PostgreSQL, waits for rollout, and
prints the URL. Re-running it is also the upgrade path. Configure it with the environment
variables in [Installer variables](#installer-variables):

```bash
VESTA_VERSION=0.7.0 \
VESTA_NAMESPACE=vesta-system \
VESTA_DATABASE_URL="postgres://user:pass@db:5432/vesta?sslmode=disable" \
  sh -c "$(curl -fsSL https://getvesta.sh/install.sh)"
```

Set `VESTA_DRY_RUN=1` to print the helm command it would run and exit.

### 1b. With the CLI

If you already have the CLI (see [Installing the CLI](#installing-the-cli)):

```bash
vesta install --postgres
vesta install --database-url "postgres://user:pass@db:5432/vesta?sslmode=disable"
```

It wraps the same helm command shown below — there is nothing it does that you could not
do by hand; it just removes the flags you would otherwise have to remember. Add
`--dry-run` to print the command instead of running it.

### 2. Helm, with a bundled database

Create the namespace first, with the metadata Helm uses to recognise its own resources:

```bash
kubectl create namespace vesta-system
kubectl annotate namespace vesta-system \
  meta.helm.sh/release-name=vesta \
  meta.helm.sh/release-namespace=vesta-system
kubectl label namespace vesta-system app.kubernetes.io/managed-by=Helm

helm install vesta oci://ghcr.io/vesta-infra/charts/vesta \
  -n vesta-system \
  --set postgres.enabled=true
```

Not `--create-namespace`. That creates the namespace without the ownership metadata, and
the chart's own `Namespace` object then collides with it — `namespaces "vesta-system"
already exists`, with the release recorded as failed even though everything else installed.
Pre-creating it with the annotations lets Helm adopt it.

The chart cannot simply stop rendering the Namespace: Helm deletes resources that
disappear between chart versions, and that is how 0.7.0 destroyed installs upgrading from
0.6.x. The template stays until the `resource-policy: keep` annotation it carries has
reached existing releases, after which removing it is safe. `install-vesta.sh` does all of
this for you.

Everything else is handled — CRDs are applied by the chart, image tags come from the chart
version, and the namespace is created for you. Pin the release with `--version 0.7.0`.

The bundled database is a single-replica StatefulSet with a PVC. Fine for evaluation and
small installs; it is still a database you have to back up. Move to another one later under
**Settings → System → Database**, which copies the data across.

### 3. Helm, with your own database

```bash
kubectl create secret generic vesta-db-secret -n vesta-system \
  --from-literal=DATABASE_URL="postgres://user:pass@db-host:5432/vesta?sslmode=disable"

helm install vesta oci://ghcr.io/vesta-infra/charts/vesta \
  -n vesta-system \
  --set api.database.existingSecret=vesta-db-secret
```

Or pass the URL directly with `--set-string api.database.url=...`, which the chart puts
into a Secret it manages.

### 4. From a checkout

Prepare the namespace as in option 2, then:

```bash
git clone https://github.com/vesta-infra/vesta-kubernetes
cd vesta-kubernetes
helm install vesta deploy/helm/vesta -n vesta-system \
  --set postgres.enabled=true \
  --set api.image.tag=0.7.0 --set ui.image.tag=0.7.0 --set operator.image.tag=0.7.0
```

Image tags are needed here and only here: the in-repo `Chart.yaml` carries a placeholder
`appVersion`, which CI replaces at package time. Charts pulled from the registry do not
need them.

Once installed, open the UI and create the first admin account at `/setup`:

```bash
kubectl port-forward -n vesta-system svc/vesta-ui 8080:80
```

### Prerequisites

| | |
|---|---|
| Kubernetes | 1.27 or newer |
| Helm | 3 |
| PostgreSQL | unless using `postgres.enabled=true` |
| cert-manager | optional, for TLS |
| metrics-server | optional, for autoscaling |

### Installer variables

Read by `install-vesta.sh`.

| Variable | Default | Meaning |
|---|---|---|
| `VESTA_VERSION` | latest published | Chart version to install |
| `VESTA_NAMESPACE` | `vesta-system` | Namespace to install into |
| `VESTA_RELEASE` | `vesta` | Helm release name |
| `VESTA_DATABASE_URL` | *unset* | External Postgres. Unset deploys the bundled one |
| `VESTA_INGRESS_CLASS` | *unset* | Ingress class for app routing |
| `VESTA_DRY_RUN` | *unset* | `1` prints the helm command and exits |

The CLI installer (`install.sh`) is a different script and reads `VESTA_VERSION` and
`VESTA_INSTALL_DIR`. See [Installing the CLI](#installing-the-cli).

### Chart values

The ones worth knowing. `helm show values oci://ghcr.io/vesta-infra/charts/vesta` lists
them all.

| Value | Default | Meaning |
|---|---|---|
| `postgres.enabled` | `false` | Deploy a bundled PostgreSQL and wire `DATABASE_URL` |
| `postgres.storage` | `10Gi` | PVC size for the bundled database |
| `api.database.existingSecret` | `""` | Secret holding `DATABASE_URL` |
| `api.database.url` | `""` | Connection string, if not using a secret |
| `api.jwt.secret` | generated | Session signing key, ≥32 chars. Reused across upgrades |
| `api.encryption.key` | generated | Encrypts TOTP secrets at rest. Reused across upgrades |
| `api.readinessPath` | `/readyz` | Set to `/healthz` if pinning an image older than 0.7.0 |
| `crdManagement.enabled` | `true` | Apply CRDs from a pre-install/pre-upgrade hook |
| `crdManagement.image` | `registry.k8s.io/kubectl` | Image the CRD hook runs |
| `selfUpdate.enabled` | `true` | Allow upgrading Vesta from the web UI |
| `selfUpdate.helmImage` | `alpine/helm:3.16.3` | Image the upgrade Job runs helm from |
| `clusterAccess.enabled` | `false` | [Full cluster access](#full-cluster-access) from the web UI. Creates a cluster-admin ServiceAccount |
| `clusterAccess.terminalImage` | `alpine/k8s:1.33.4` | Image for the kubectl terminal. Needs a shell and kubectl |
| `config.ingressClassName` | `""` | Ingress class for deployed apps |
| `certManager.enabled` | `false` | Issue TLS certificates via cert-manager |
| `config.domain` | `apps.getvesta.sh` | Default domain for app ingresses |
| `config.clusterIssuer` | `""` | Default ClusterIssuer for apps. Managed from Settings → SSL Certificates; set here only to seed it |
| `certManager.namespace` | `cert-manager` | Where cert-manager runs. Issuer credentials are written there, since that is where a ClusterIssuer's secretRefs resolve |
| `api.ingress.enabled` | `false` | Expose the API through an Ingress |
| `api.ingress.host` | `kubernetes.getvesta.sh` | API ingress hostname |
| `ui.enabled` | `true` | Deploy the web UI |
| `ui.ingress.enabled` | `false` | Expose the UI through an Ingress |
| `ui.ingress.host` | `ui.getvesta.sh` | UI ingress hostname |
| `operator.image.tag` / `api.image.tag` / `ui.image.tag` | chart appVersion | Pin component images. Not normally needed |

### API environment variables

Set by the chart; listed for anyone running the API outside Kubernetes.

| Variable | Required | Meaning |
|---|---|---|
| `DATABASE_URL` | yes | PostgreSQL connection string |
| `JWT_SECRET` | yes | Session signing key, ≥32 bytes. Changing it signs everyone out |
| `PORT` | no | Listen port, default `8090` |
| `VESTA_ENCRYPTION_KEY` | no | base64 32 bytes. Without it, authenticator-app 2FA is unavailable; passkeys still work |
| `VESTA_NAMESPACE` | no | Namespace Vesta is installed in, for version reporting and self-update |
| `VESTA_RELEASE_NAME` | no | Helm release name, for self-update |
| `VESTA_HELM_IMAGE` | no | Image the upgrade Job runs helm from |
| `VESTA_PUBLIC_URL` | no | Externally reachable base URL, used to build links in email. Settings → Platform overrides it |
| `VESTA_TRUSTED_PROXIES` | no | CIDRs whose `X-Forwarded-For` may be trusted. Unset trusts none. Settings → Platform overrides it |
| `VESTA_ALLOWED_ORIGINS` | no | Browser origins allowed for WebSockets and passkeys. Settings → Platform overrides it |
| `VESTA_CLUSTER_ACCESS_SERVICE_ACCOUNT` | no | ServiceAccount the Cluster pages act as. Unset turns them off |
| `VESTA_CLUSTER_TERMINAL_IMAGE` | no | Image for the kubectl terminal |
| `VESTA_CLUSTER_ACCESS_OWN_CREDENTIALS` | no | Development only: `true` browses with your own kubeconfig. Ignored inside a cluster |
| `CERT_MANAGER_NAMESPACE` | no | Where cert-manager runs, for issuer credentials |

## Upgrading

```bash
helm upgrade vesta oci://ghcr.io/vesta-infra/charts/vesta \
  -n vesta-system --reset-then-reuse-values
```

CRDs are applied automatically by a pre-upgrade hook, so the manual `kubectl apply` of
five CRD URLs that earlier versions required is gone. Schema changes land before the new
operator starts reconciling against them.

`--reset-then-reuse-values` rather than `--reuse-values`: the latter carries old values
forward wholesale and silently drops new chart defaults, which is how an upgrade ends up
running new images against the previous release's configuration.

### With the CLI

```bash
vesta upgrade                      # to the latest release
vesta upgrade --chart-version 0.7.0
vesta status                       # what is running, and whether an update exists
```

`vesta upgrade` deliberately takes no configuration flags. The installed values are
carried forward, and re-specifying them on upgrade is how a setting nobody meant to touch
quietly changes.

### From the web UI

An admin can upgrade under **Settings → System**. Vesta checks for new releases daily,
shows a banner when one exists, and applies it by running `helm upgrade` in a Job — so
Helm stays the source of truth and a later manual upgrade will not revert it.

The API restarts partway through, so the page briefly loses its connection and reconnects
on its own. Turn the outbound check off with the toggle on that page for an air-gapped
cluster, or disable the feature entirely with `--set selfUpdate.enabled=false`.

### If you are on 0.7.0

**Do not upgrade to 0.7.0, and if you are already on it, read this.**

Chart 0.7.0 stopped rendering the `Namespace` object that 0.6.x rendered. Helm deletes
resources that disappear between chart versions, so upgrading from 0.6.x to 0.7.0 deleted
the `vesta-system` namespace and everything inside it: the API, operator and UI, the JWT
and encryption secrets, the Helm release itself, and any VestaProjects. VestaApps survived
only because their finalizer blocked deletion, which also left the namespace stuck
`Terminating`.

Workloads in `{project}-{env}` namespaces are not affected and keep serving.

If it has happened to you:

1. **Do not reinstall Vesta yet.** Every VestaApp now carries a deletion timestamp, and
   the operator deletes their Deployments, Services and Ingresses on startup.
2. Back up the CRs while the finalizers still hold them:
   `kubectl get vestaapps -n vesta-system -o yaml > vestaapps.yaml`, and the same for
   `vestasecrets -A`.
3. Strip the finalizers **with the operator still down**, so the cleanup never runs:
   `kubectl get vestaapps -n vesta-system -o name | xargs -I{} kubectl patch {} -n vesta-system --type=merge -p '{"metadata":{"finalizers":null}}'`
4. Let the namespace finish terminating, then install 0.7.1 pointing at your existing
   database, and re-apply the backed-up CRs with `deletionTimestamp`, `finalizers`,
   `resourceVersion` and `uid` removed.

0.7.1 restores the namespace template with `helm.sh/resource-policy: keep`, so Helm will
not delete it even if the template is dropped again, and CI now fails any chart that stops
rendering a resource an earlier release rendered.

### Upgrading from 0.6.x

Nothing to do beyond the usual `helm upgrade`. The CRD hook adopts CRDs that earlier
versions installed by hand, so the manual applies can simply stop.

One caveat: 0.7.0 moves the API's readiness probe to `/readyz`, which earlier images do
not serve. If you pin `api.image.tag` to something older than 0.7.0, also set
`api.readinessPath=/healthz` or the pod will never become Ready.

### Rolling back

```bash
helm rollback vesta -n vesta-system
```

CRDs are deliberately not rolled back. Removing fields from a CRD would prune them from
resources already using them, which loses data rather than restoring it.

## Usage

### Deploy an app via API

```bash
curl -X POST https://<api-host>/api/v1/apps/my-app/deploy \
  -H "Authorization: Bearer <token>" \
  -d '{"tag": "v1.2.3", "environment": "production"}'
```

### Deploy via CLI

```bash
vesta deploy my-app --tag v1.2.3 --env production
```

### Creating and cloning apps

A new app is created **stopped**, so its secrets, volumes and addons can be set up before
anything runs. Press **Start** on its page, or call `POST /api/v1/apps/<app>/start`. Until
that first start its cron jobs are held too, and deploying sets the image without running it.
To skip this in automation, send `"start": true` when creating the app. Apps created from a
template start straight away.

Cloning an app or an environment leaves its hostnames, certificates and routing behind. A
cloned app is created stopped. If your instance has a domain template, the clone still gets
the hostname that template gives it.

### Connecting GitHub without a GitHub App

**Settings -> Integrations -> Add with access token** takes a fine-grained token with
*Contents: read* and *Commit statuses: write*, or a classic one with the `repo` scope. It
covers private repositories, the repository picker and build statuses. Unlike an App it does
not deliver pushes by itself: add a webhook to each repository that should deploy on push,
using the URL and secret shown after connecting. Only github.com is supported.

### App config from git

A project's apps can be described in YAML files in a git repository and synced from there,
under **Config from git** on the project page or with `vesta config`.

```bash
vesta config export --project shop > apps.yaml              # commit this
vesta config add acme/config --project shop --path deploy   # shows what would change
vesta config sync --project shop
```

- Vesta manages only the settings the files mention. Leave image tags out, as the export
  does, and `POST /apps/:id/deploy` keeps deciding what runs.
- Syncing is by hand unless you turn on automatic sync, which applies an app when its
  description in git changes. A change made in Vesta is shown, not undone.
- Every app is tried on the cluster first, and nothing is applied if one is refused.
- Only apps can be described. Secrets stay in Vesta.

### Somewhere to keep your images

Building from Git needs a registry to push to. **Templates -> Container Registry** sets one
up for a project, either way ending with a registry credential to pick when creating an app:

- **Host one here** runs the open-source `registry:2` in one of the project's environments.
  It needs a hostname pointing at your ingress controller and a certificate your nodes trust,
  because nodes pull images over HTTPS and cannot resolve in-cluster names. The login is
  generated, and its password is shown once for use by outside CI.
- **Use an existing one** stores the login for Docker Hub, GHCR, ECR, Harbor or any other
  registry, and checks it. This is the same credential as under Secrets.

Then set the app's image repository to `<registry host>/<name>` and choose the credential as
its pull secret. Vesta's builds push with the first pull secret listed.

Deleting the app does not delete the credential. To run one registry for the whole instance,
installed with Vesta itself, use the chart's `containerRegistry` values instead.

### Two-factor authentication

Users enrol under Settings -> General -> Two-Factor Authentication. Two factor types are
supported and either satisfies a login:

- **Passkeys** (WebAuthn) -- Touch ID, Windows Hello, or a hardware security key. Requires
  the UI to be served over HTTPS; browsers refuse the API outside a secure context, with
  `localhost` the one exception.
- **Authenticator apps** (TOTP) -- a six-digit code from 1Password, Authy, Google
  Authenticator and the like. Requires `VESTA_ENCRYPTION_KEY`; see below.

Enrolling the first factor of either kind also issues ten single-use recovery codes, shown
once. Adding a second factor later does not reissue them, so codes already written down
stay valid. They can be regenerated from Settings, which invalidates the previous set.

**Requiring 2FA for admins.** An admin can turn this on under Settings -> Roles -> Two-Factor
Policy; it takes effect without a redeploy. Admins who already exist and hold no factor are
not locked out -- their next sign-in stops at an enrollment screen instead, reachable only
by the enrollment endpoints. While the policy is on, an admin cannot remove their last
factor, and recovery codes do not count as one.

**Changing your factors takes a fresh confirmation.** A session proves who signed in, not
who is at the keyboard now, so anything that could weaken the account asks for a password
or a passkey again first: removing an authenticator app, removing a passkey, regenerating
recovery codes, and adding a factor to an account that already has one. Regeneration is
included because codes lifted from a stolen session would otherwise outlive the password
change the victim makes afterwards, and addition because someone who cannot take your
factor away can otherwise register their own beside it and keep access indefinitely.

Enrolling the *first* factor is exempt. There is nothing to prove possession of yet, and
requiring it would make mandatory enrollment at login impossible -- that user has no factor
by definition, which is why they are being asked for one.

The confirmation produces a single-use grant that expires in five minutes and is sent in
an `X-Vesta-Reauth` header. One grant authorises exactly one change. Anti-lockout is
checked before the grant is spent, so a removal the policy forbids does not cost a
confirmation that would have to be repeated.

**Locked-out users.** An admin can clear another user's factors from Settings -> Users ->
Reset 2FA. This is the escape hatch for someone who has lost both their device and their
recovery codes; without it such an account is unreachable. The reset is atomic, clears the
lockout timer along with the factors, is audit-logged as `mfa_admin_reset`, and requires
the admin to confirm their own identity first. Admins cannot reset themselves this way --
that would sidestep the anti-lockout rule -- and under a mandatory policy the reset user is
asked to enrol again at their next sign-in rather than being let through without a factor.

**Login becomes a two-step exchange.** `POST /auth/login` no longer always returns a
session. When the account holds a factor it returns `{"mfaRequired": true, "token": ...}`,
where the token reaches only the verification endpoints and expires in five minutes.
Exchange it at `POST /auth/mfa/verify` (which accepts either a TOTP code or a recovery
code -- it tells them apart by shape) or through the WebAuthn assertion endpoints. Scripts
using API keys (`vst_...`) are unaffected: they are separate credentials and never carry a
second factor.

Failed verifications are rate-limited per user in Postgres -- five failures in fifteen
minutes locks the account for fifteen, ten locks it for an hour -- so the counter holds
across API replicas and restarts.

**`VESTA_ENCRYPTION_KEY`.** TOTP secrets have to be readable to generate a comparison code,
so they are stored encrypted with AES-256-GCM rather than hashed. The Helm chart generates
the key on first install and reuses it across upgrades. Rotating or losing it does not sign
anyone out, but it does make every enrolled authenticator app unverifiable -- those users
fall back to recovery codes and re-enrol. Passkeys need no key and are unaffected. If the
key is absent the API still starts and passkeys still work; authenticator-app enrollment
reports itself unavailable.

**Passkeys behind a proxy.** The relying party is derived from the browser's `Origin`
header, not the API's own `Host`, because the UI and API sit on different hostnames in the
default chart and the dev proxy rewrites `Host`. Set `VESTA_ALLOWED_ORIGINS` to pin which
browser origins may complete a ceremony; left unset, any syntactically valid domain is
accepted.

### Log drains

Pod logs are read on demand and not retained — when a pod is replaced, its logs are gone. A
log drain ships them somewhere that keeps them. Enable the collector, then define drains:

```bash
helm upgrade vesta oci://ghcr.io/vesta-infra/charts/vesta \
  -n vesta-system --reuse-values --set logging.enabled=true

vesta drains create -f central.yaml
vesta drains list
```

```yaml
name: central-logging
type: loki
config:
  host: loki.monitoring.svc
  port: 3100
```

This one ships every project's logs. Add `project: shop` to limit it to one. With project roles
enforced, a drain takes maintainer access everywhere it reads from, and one for every project
takes an administrator.

Eight destinations: `http`, `loki`, `syslog`, `elasticsearch`, `datadog`, `s3`,
`openobserve` and `forward`.

`forward` sends to a Fluent Bit or Fluentd aggregator you already run, which keeps owning
where logs finally go. Records arrive already tagged and enriched — `vesta_project`,
`vesta_namespace` and `vesta_app` are set before any output runs — so the aggregator's own
routing can match on those instead of re-deriving them from Kubernetes metadata.

```yaml
name: central-aggregator
type: forward
config:
  host: fluentd.logging.svc
  port: 24224
credentials:
  SHARED_KEY: "..."
```

OpenObserve has its own type, which fills in the ingest path and timestamp field:

```yaml
name: openobserve
type: openobserve
config:
  endpoint: https://openobserve.example.com   # base URL only, no path
  organization: default
  stream: vesta
credentials:
  USER: you@example.com
  PASSWORD: "..."
```

Anything else accepting JSON over HTTP works through the `http` type. There, set `dateKey`
to whatever field the destination reads event time from. Leave it unset and records carry
`timestamp`, which most services accept — but a destination expecting its own field will
silently stamp every record with its ingestion time instead, and that only becomes visible
when a backlog drains and an hour of logs shares one timestamp. OpenObserve reads
`_timestamp`, which is half of why it gets a type of its own.

**Scope is the attachment.** A drain with no `project` covers every app; add `project`,
`environment` or `app` to narrow it. An app ships to *every* drain whose scope covers it, so
a project drain adds to the platform one rather than replacing it — which is what makes
"everything to S3, plus this project to Datadog" a two-line configuration.

To exempt individual apps, list them under `excludeApps`:

```yaml
name: central-logging
type: s3
excludeApps:
  - payments            # excluded wherever it runs
  - shop-staging/api    # only this project's copy
config:
  bucket: credpal-logs
```

A bare name exempts the app in every namespace the drain covers; qualifying it with the
namespace narrows that to one, which matters when two projects run an app of the same name.
`enabled: false` turns the whole drain off instead, keeping its configuration and
credentials for when it comes back.

**Credentials never reach the drain.** Put them under a separate `credentials:` key and Vesta
writes them to a Secret, storing only a reference:

```yaml
name: datadog
type: datadog
config:
  site: datadoghq.eu
credentials:
  API_KEY: "..."
```

Each entry under `credentials:` is one value, named by the key it is stored under —
`USER` and `PASSWORD` for basic auth, `API_KEY`, `AUTH`, `SHARED_KEY`,
`AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. Those names are also the environment
variables the collector reads, so what you see here is what the running config references.

A CRD is readable by anyone with `get` on the type, so an API key there would be a leak
however it arrived. The generated collector configuration references the Secret through the
environment and never contains the value either.

**Delivery is reported, not assumed.** Each drain's status carries records delivered and
errors, read from the collector's own metrics. Without that, a misconfigured destination is
indistinguishable from an app that logged nothing, and the first sign of trouble is an empty
dashboard during an incident.

Only pods carrying Vesta's app label are shipped. The cluster's own components — including
Vesta's API, whose logs contain request detail — are deliberately not routed to app drains.

### Ingress middlewares

Rate limits, basic auth, IP allow lists, CORS headers and the rest are defined once as
middlewares and attached to as many app environments as you like. A middleware lives in
`vesta-system`; the operator projects it into each namespace that uses it and withdraws it
when the last app detaches.

A middleware can belong to one project (`project: shop`, or the Project field in its form).
Only that project's apps can then use it, including apps synced from git.

```bash
vesta middlewares list
vesta middlewares create -f office-only.json
vesta middlewares attach office-only --app shop --env production
vesta middlewares detach office-only --app shop --env production
```

```json
{
  "name": "office-only",
  "type": "ipAllowList",
  "description": "Office and VPN ranges",
  "config": { "sourceRange": ["10.0.0.0/8", "203.0.113.7"] }
}
```

The `raw` type takes YAML or JSON, and accepts a whole `Middleware` manifest — paste one
straight from Traefik's docs or from `kubectl get middleware -o yaml` and Vesta takes its
`spec`:

```yaml
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: coraza-forward-auth
spec:
  forwardAuth:
    address: http://coraza-waf.my-namespace.svc.cluster.local:9080
    trustForwardHeader: true
```

Ten types have validated forms in the UI — `rateLimit`, `basicAuth`, `ipAllowList`,
`headers`, `stripPrefix`, `compress`, `retry`, `circuitBreaker`, `buffering` — plus `raw`,
which passes a Traefik middleware spec through untouched for plugins and anything without
a form.

**Order matters.** Traefik runs middlewares in the order listed, and the order changes
behaviour: an allow list above a basic-auth check rejects unknown addresses without
prompting them for a password, while the reverse prompts first. The attachment list is
ordered for that reason, and Vesta puts its own HTTPS/domain redirects ahead of yours so a
request about to be 301'd spends no rate-limit budget.

Per environment, the list either inherits the app-level one or replaces it. An empty list
is a replacement, not an absence — it is how one environment opts out of a middleware the
app otherwise applies everywhere.

Middlewares are a Traefik feature. On ingress-nginx, Vesta applies the ones with a faithful
equivalent as annotations: `rateLimit`, `basicAuth`, `ipAllowList`, and the CORS settings of
`headers`. The rest do nothing there, and the app's Middlewares section says so. NGINX also
differs in a few ways:

- It runs its checks in its own order, not the order listed.
- `rateLimit` and `ipAllowList` go by client IP. Behind a load balancer, set
  `use-forwarded-headers` on ingress-nginx first, or an allow list can block everyone.
- Several allow lists admit only addresses on all of them. Only the first `basicAuth` and the
  first CORS configuration are used.
- `basicAuth` holds an NGINX worker for around 65 ms per request, because passwords are stored
  as bcrypt, and every app behind that NGINX waits. In a test with one worker, 8 busy clients
  slowed an unrelated page from 1 ms to about 470 ms. Keep it to low-traffic apps.

[ingress-nginx was retired in March 2026](https://www.kubernetes.io/blog/2025/11/11/ingress-nginx-retirement/)
and gets no security fixes. Prefer Traefik for new installs.

`rateLimit` needs an `average`. Set `burst` too: Traefik's default of 1 rejects ordinary
pages that load several files at once. Behind load balancers or a CDN, set
`sourceCriterion.ipDepth` to how many there are, or every visitor shares one limit, and
have Traefik trust their `X-Forwarded-For` header:

```json
{
  "name": "api-limit",
  "type": "rateLimit",
  "config": { "average": 20, "burst": 50, "sourceCriterion": { "ipDepth": 1 } }
}
```

`basicAuth` takes usernames and passwords directly:

```json
{
  "name": "staging-gate",
  "type": "basicAuth",
  "config": { "users": [{ "username": "alice", "password": "…" }] }
}
```

Passwords are bcrypt-hashed before anything is written and stored in a Secret Vesta owns in
`vesta-system`, which the operator copies into each namespace the middleware is projected
into. The middleware itself only ever holds a secret name and the list of usernames — a CRD
is readable by anyone with `get` on the type, so a password there would be a leak however
it arrived. They are never readable afterwards, so editing shows each account with a blank
password meaning "leave this one alone"; type a new one to rotate it, or remove the row to
revoke access.

If you would rather manage the htpasswd data yourself, set `secretName` instead and Vesta
leaves that Secret alone. Setting both is refused rather than silently preferring one.

**Vesta's own domain** can have middlewares too: **Settings → SSL Certificates → Dashboard
Middlewares**, for admins. They cover everything on that hostname, including git webhooks and
CI calls to the API. `basicAuth` and `stripPrefix` are not offered there, because they would
break signing in. If an allow list shuts you out, port-forward to the dashboard's service,
which skips the ingress, and remove it. Only admins can edit a middleware while it is in use
there. A separate `api.ingress` hostname is not covered; set annotations on it in Helm.

Middleware is a Traefik feature. On another ingress class the middleware reports itself
inactive with the reason, rather than accepting configuration that would never take effect.

### HTTPS redirects

By default Vesta stamps a Traefik `redirectScheme` Middleware on each TLS-enabled app. Many
Traefik installations already redirect at the entrypoint:

```
--entryPoints.web.http.redirections.entryPoint.to=:443
--entryPoints.web.http.redirections.entryPoint.scheme=https
```

That runs before any router or middleware is consulted, so the per-app middleware adds
nothing. And it is not free: Traefik drops an **entire router** when it cannot resolve a
referenced middleware, so a redundant one is an extra way for the route to 404. Turn it off
platform-wide:

```yaml
apiVersion: kubernetes.getvesta.sh/v1alpha1
kind: VestaConfig
spec:
  httpsRedirect: none      # or "middleware" (default)
```

or per app under `spec.ingress.httpsRedirect`, which overrides the platform setting in
either direction. Switching to `none` deletes the middlewares Vesta created and withdraws
the annotations referencing them.

### Troubleshooting: "middleware ... does not exist"

If Traefik logs this on every router for an app:

```
ERR error="middleware \"<ns>-<app>-https-redirect@kubernetescrd\" does not exist"
```

check whether Traefik is running with `safeNaming` enabled:

```bash
kubectl get deploy -n traefik traefik \
  -o 'jsonpath={.spec.template.spec.containers[0].args}' | tr ',' '\n' | grep -i safe
```

`--providers.kubernetescrd.safeNaming=true` changes the internal name Traefik registers a
CRD-sourced middleware under, so the conventional `<namespace>-<name>@kubernetescrd`
reference that Vesta — and Traefik's own documentation — writes into the
`traefik.ingress.kubernetes.io/router.middlewares` annotation no longer matches. The
`Middleware` object is present and readable; Traefik just has it filed elsewhere.

This is worth knowing because the failure is severe and misleading. Traefik drops the
**entire router** when it cannot resolve a referenced middleware, so the symptom is a 404 on
every request rather than a missing redirect — and `kubectl get middleware` shows the object
sitting right there, which sends you looking at the wrong thing.

Turn it off where it is actually defined. If it came from `additionalArguments` in your
Traefik values, `--set providers.kubernetesCRD.safeNaming=false` will **not** override it —
it adds an unrelated key while the original argument survives. Edit the values file:

```yaml
additionalArguments:
  - "--providers.kubernetescrd.safeNaming=true"   # remove this line
```

Then confirm the argument is gone from the running Deployment before concluding anything
about whether it helped.

If you would rather keep `safeNaming`, Vesta's own HTTPS redirect middleware can be turned
off entirely — see [HTTPS redirects](#https-redirects). That removes Vesta's dependency on
the annotation, though any middleware you attach yourself is still subject to the same
mismatch.

### Full cluster access

Off by default. When on, instance admins get a **Cluster** page showing every resource in the
cluster, custom ones included, with YAML editing, events, pod logs and a `kubectl` terminal.

```bash
vesta cluster-access enable     # and: vesta cluster-access disable
```

That runs `helm upgrade` with `clusterAccess.enabled=true` on the version you already have. Your
own kubeconfig needs cluster-admin rights.

**Turning it on makes Vesta as powerful as a cluster admin.** Anyone who takes over an instance
admin's account, or the Vesta API, can then reach everything in the cluster. What limits it:

- The rights belong to a separate ServiceAccount. The one Vesta normally runs as is unchanged,
  apart from being allowed to request tokens for the new one. Those last an hour and are not
  stored. Disabling removes the account.
- Only instance admins who are signed in can use it. API keys are refused, whatever their scope.
- Changing or deleting anything, showing Secret values and opening the terminal need your
  password or passkey again, which lasts 30 minutes.
- Those actions are in the audit log. Commands typed in the terminal are not, only that it was
  opened.

The terminal is a pod in Vesta's namespace. It is removed when you close it, or within minutes
if the connection is lost, and never lives longer than 4 hours. Editing something Vesta manages,
such as an app's Deployment, is undone the next time the operator checks it: change the app
instead.

### Pod sizes

Apps pick a resource preset rather than setting requests and limits by hand. Two families
are built in:

| | CPU | Memory | CPU limit | Memory limit |
|---|---|---|---|---|
| `xxsmall` | 50m | 64Mi | 100m | 128Mi |
| `xsmall` | 100m | 128Mi | 250m | 256Mi |
| `small` | 250m | 256Mi | 500m | 512Mi |
| `medium` | 500m | 512Mi | 1 | 1Gi |
| `large` | 1 | 1Gi | 2 | 2Gi |
| `xlarge` | 2 | 2Gi | 4 | 4Gi |
| `mem-xsmall` | 62m | 256Mi | 125m | 512Mi |
| `mem-small` | 125m | 512Mi | 250m | 1Gi |
| `mem-medium` | 250m | 1Gi | 500m | 2Gi |
| `mem-large` | 500m | 2Gi | 1 | 4Gi |
| `mem-xlarge` | 1 | 4Gi | 2 | 8Gi |

The balanced sizes run roughly one core per gigabyte, which suits most request-handling
services. The `mem-` sizes run about one core per four gigabytes, for workloads that hold
far more in memory than they compute over — JVM services, in-process caches, anything that
loads a large dataset at startup. Putting those on a balanced size means either paying for
CPU that idles, or being throttled long before the memory is used.

Replace them entirely with `config.podSizeList` in values.yaml; the names are yours to
choose, and apps reference them by name.

### Copying env vars and secrets

Every env var and revealed-secret panel has a **Copy as .env** button that puts the whole
set on the clipboard in `KEY=value` form, ready to paste into another app or an `.env`
file. Values containing spaces, `#` or newlines are quoted and escaped so the output
pastes back through **Import .env** unchanged.

Secrets expose the button only once values are revealed, so it carries the same
admin-or-project-owner gate and 30-second auto-hide as the reveal itself.

### Secrets from Vault or OpenBao

An administrator connects a server under **Settings -> Integrations -> Secret stores** and
chooses the projects that may use it. A shared secret can then name a path in it instead of
holding values.

- The operator reads the values, every five minutes unless the store says otherwise, into the
  Kubernetes Secret apps already use. Apps restart only when a value changed.
- If the store cannot be read, or a value has gone from it, the last values stay in use and
  the secret shows why.
- `{environment}` in a path, and `{project}` in the store's path prefix, are filled in by the
  operator. It takes them from the namespace, so a project cannot read another's by naming it.
- Kubernetes sign-in uses a token issued only for the audience `vault`, which the cluster
  itself does not accept. The Vault role must set `audience=vault`.
- The values are in no Vesta object and no project export. A backup of the whole installation
  carries the store's credential, encrypted, like the others.

In the cluster, a store is a `VestaSecretStore` in `vesta-system`, and a shared secret is a
`VestaSecret` with `spec.externalSecret`.

### Moving a project to another Vesta instance

A project can be exported as an encrypted bundle carrying its apps, configuration, env
vars, secrets, shared secrets and the registry credentials its images need.

Each Vesta installation holds an X25519 keypair, generated on first use and stored as the
`vesta-instance-identity` Secret in `vesta-system`. A bundle is sealed to one instance's
public key, so the file is inert to everyone else -- including whoever carries it. Nothing
about its contents is readable from the outside: only the recipient fingerprint is
cleartext, so an instance can tell a misdirected bundle from a corrupted one.

**On the target instance**, copy the public key from Settings -> Instance Identity:

```
vesta1:pub:MCowBQYDK2VuAyEA9k3...
```

**On the source instance**, from the project page or the CLI:

```bash
vesta project export acme \
  --recipient-key @target.pub \
  --out acme.bundle.json \
  --api-url https://vesta.staging.example.com --token "$SOURCE_TOKEN"
```

**On the target instance**, from **Projects → Import from another instance**, or with the CLI:

```bash
vesta project import \
  --file acme.bundle.json \
  --api-url https://vesta.prod.example.com --token "$TARGET_TOKEN"
```

Notes:

- Export requires admin or project owner -- the bundle holds every secret in the project,
  so it is gated exactly like revealing one. Import requires admin, because it can create
  instance-level registry credentials.
- An existing project is never overwritten. If the name is taken, import fails and you
  re-run with `--as <new-name>`; app specs are rewritten to the new project name.
- Import is not atomic. Kubernetes has no transaction, so a failure partway through
  reports what was created and leaves it in place rather than deleting more than it made.
- Losing `vesta-instance-identity` makes every bundle previously sealed for that instance
  permanently unreadable. Back it up alongside your database.

### Backing up the whole installation

A backup is one file holding the whole Vesta installation, encrypted with a passphrase. Use
it to move to a new cluster, or to recover when the old one is gone. Unlike a project
bundle, it does not need the target to exist yet.

```bash
vesta backup create --out vesta-backup.json              # asks for a passphrase
vesta backup restore vesta-backup.json --preview         # on the new installation
vesta backup restore vesta-backup.json
vesta backup start-apps                                  # once your data is loaded
```

The same is in the UI under **Settings → Backup**. In scripts, give the passphrase with
`--passphrase-file` or `VESTA_BACKUP_PASSPHRASE`, and use an API key with the admin scope.

| In the backup | Not in the backup |
|---|---|
| Projects, environments, apps and their rollback history | **Data in add-ons and volumes**: back that up separately |
| Env vars, secrets, registry credentials, add-on passwords | Container images |
| TLS certificates and SSL providers made in Vesta | SSL providers made outside Vesta |
| Middlewares, log drains, git connections and config sources | Helm values, such as your domain and database settings |
| Users, passwords, second factors, teams, roles, API keys | Audit log, build and notification history, cost history |
| Notification channels, alert rules, pending scheduled deploys | |

- **Nothing that exists is changed**, so a restore can be run again after a failure.
- **Apps come back stopped**, with their cron jobs held, so you can load databases first.
  `--start-apps` skips that. Do not use it while the old cluster still runs, or both will do
  the same work.
- A user who already has an account on the new installation, by email or username, keeps that
  account and its password. Their projects, teams and API keys are attached to it.
- API keys keep working, so CI needs no change if the domain stays the same.
- Passkeys only work if Vesta keeps the same domain.
- **The file and passphrase together give access to everything Vesta holds.** Keep them
  apart. A lost passphrase cannot be recovered.

## Installing the CLI

### Install script (macOS & Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/vesta-infra/vesta-kubernetes/develop/install.sh | sh
```

The script picks the right build for your OS/arch, verifies the SHA-256 checksum, and
installs to `/usr/local/bin`. Override either with environment variables:

```bash
curl -fsSL https://raw.githubusercontent.com/vesta-infra/vesta-kubernetes/develop/install.sh \
  | VESTA_VERSION=0.6.2 VESTA_INSTALL_DIR="$HOME/.local/bin" sh
```

### Manual download

Grab an archive from the [releases page](https://github.com/vesta-infra/vesta-kubernetes/releases)
-- `vesta_<version>_<os>_<arch>.tar.gz` for macOS/Linux, `.zip` for Windows -- verify it
against `checksums.txt`, extract, and put `vesta` on your `PATH`.

### From source

```bash
make cli-install                          # builds and installs to /usr/local/bin
make cli-install CLI_INSTALL_DIR=~/.local/bin
```

Confirm the install:

```bash
vesta version
```

### Cutting a CLI release

Pushing a `v*` tag runs [`.github/workflows/release-cli.yaml`](.github/workflows/release-cli.yaml),
which cross-compiles the CLI for darwin/linux (amd64 + arm64) and windows/amd64 and
attaches the archives plus `checksums.txt` to the GitHub release. To produce the same
artifacts locally:

```bash
make cli-release            # writes dist/cli/
```

### Updating the CLI

```bash
vesta self-update                    # to the latest release
vesta self-update --version 0.7.0    # to a specific one
vesta self-update --dry-run          # show what would be downloaded and replaced
```

Downloads the release archive for your platform, verifies it against the release's
published `checksums.txt`, and replaces the running binary. The replacement is a rename,
so an interrupted update leaves the working binary in place rather than a half-written
one. Re-running `install.sh` does the same job.

Refuses to replace a development build without `--force`, and refuses to go backwards
without it either. If the binary lives somewhere unwritable it will tell you to re-run
with sudo rather than failing obscurely. Windows is not supported yet — download the
`.zip` from the releases page.

### CLI command reference

| Command | Purpose |
|---|---|
| `vesta install` | Install the platform with Helm |
| `vesta upgrade` | Upgrade the platform; CRDs come with it |
| `vesta status` | Running versions, and whether an update is available |
| `vesta cluster-access enable/disable` | Turn [full cluster access](#full-cluster-access) in the web UI on or off |
| `vesta self-update` | Replace this binary with the latest release |
| `vesta apps` / `vesta deploy` | Manage and deploy applications |
| `vesta builds` / `vesta build` | Trigger and inspect builds |
| `vesta project export/import` | Move a project between instances |
| `vesta backup create/restore/start-apps` | [Back up the whole installation](#backing-up-the-whole-installation) and restore it elsewhere |
| `vesta config` | [Keep apps in git as YAML](#app-config-from-git) and sync them |
| `vesta secrets` | Manage secrets (values are write-only) |
| `vesta version` | Print the CLI version |

All commands accept `--api-url` and `--token`, so one CLI can address several instances.

## Project Structure

```
vesta-kubernetes/
├── operator/          # Kubernetes operator (Go/Kubebuilder)
├── api/               # REST API server (Go/Gin)
├── ui/                # Web dashboard (React/TypeScript/Tailwind)
├── cli/               # CLI tool (Go/Cobra)
└── deploy/helm/vesta/ # Helm chart
```

## Development

```bash
# Start PostgreSQL
docker compose up postgres

# Operator
cd operator && go run .

# API server
DATABASE_URL="postgres://vesta:vesta-dev@localhost:5433/vesta?sslmode=disable" make run-api

# UI
cd ui && npm install && npm run dev

# CLI
cd cli && go build -o vesta . && ./vesta --help
```


 helm upgrade vesta oci://ghcr.io/vesta-infra/charts/vesta \
  -n vesta-system --version 0.7.4 --set ui.ingress.enabled=true \
  --set ui.ingress.host=k8.vesta.com \
  --set ui.ingress.tls=true \
  --set ui.ingress.clusterIssuer=letsencrypt-prod \
  --set ui.ingress.ingressClassName=traefik --reset-then-reuse-values

   helm upgrade vesta oci://ghcr.io/vesta-infra/charts/vesta \
  -n vesta-system --version 0.7.4  --reset-then-reuse-values

```
kubectl apply -f - <<EOF
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: vesta-ui
  namespace: vesta-system
spec:
  rules:
    - host: k8.getvesta.sh
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: vesta-ui
                port:
                  number: 80
EOF
```

## License

[GPL-3.0](LICENSE)
