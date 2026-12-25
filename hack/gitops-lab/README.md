# GitOps lab

A local test bench for Vesta's git → build → deploy path. Open-source git servers and CI
systems run under podman compose, next to the kind cluster, and push at a Vesta running on
your machine. Vesta hosts none of this.

```
 Mac                               podman network "kind"
 ┌──────────────┐  webhook / API   ┌───────────┐  ┌───────────────┐  ┌──────────────┐
 │ Vesta API    │◀─────────────────│ gitea   │  │ gitea-runner│──│ dind (docker)│
 │ :8092        │  host.containers │ :3300     │  └───────────────┘  └──────┬───────┘
 │ operator     │     .internal    └───────────┘   woodpecker / gitlab      │ push
 └──────┬───────┘                                   (profiles)             ▼
        │ kubeconfig      ┌─────────────────────────────┐            ┌──────────────┐
        └────────────────▶│ kind node (build Jobs, apps)│──── pull ─▶│ registry:5000│
                          └─────────────────────────────┘            └──────────────┘
```

## Bring it up

1. **Cluster**: follow [setup/kind-registry.md](setup/kind-registry.md). You run those steps
   yourself.
2. **Vesta** (from `vesta-kubernetes/`). `api/.env` pins `PORT=8090`, which OrbStack already
   holds, and `make run-api` sources it last, so override after sourcing:
   ```
   podman compose -f hack/gitops-lab/compose.yaml up -d vesta-db
   hack/gitops-lab/setup/run-vesta.sh operator   # only if the cluster has no Vesta operator already
   hack/gitops-lab/setup/run-vesta.sh api        # another
   ```
   Do not use `make run-operator` / `make run-api` here: they follow your shell's
   `KUBECONFIG`, which may name a real cluster. `run-vesta.sh` uses a private kubeconfig
   holding only `kind-local-cluster`, and refuses any server that is not on loopback.
3. **Git + CI**:
   ```
   hack/gitops-lab/setup/gitea-bootstrap.sh   # Gitea, registry, dind, Actions runner, repos
   hack/gitops-lab/setup/vesta-bootstrap.sh     # admin, token, project lab, env dev, apps
   hack/gitops-lab/setup/wire.sh secrets        # VESTA_URL / VESTA_TOKEN as Actions secrets
   ```
   Add `127.0.0.1 gitea woodpecker gitlab` to `/etc/hosts` to use the web UIs at
   http://gitea:3300 (user `labadmin`, password in `hack/gitops-lab/.env`).

Optional CI systems:
```
podman compose -f hack/gitops-lab/compose.yaml --profile woodpecker up -d   # then log in at http://woodpecker:8000
podman compose -f hack/gitops-lab/compose.yaml --profile gitlab up -d       # ~4 GB; stop woodpecker first
```
Woodpecker needs an OAuth app in Gitea (Site admin → Applications, redirect
`http://woodpecker:8000/authorize`), with its id and secret in `.env` as
`WOODPECKER_GITEA_CLIENT` / `WOODPECKER_GITEA_SECRET`. Then activate the repo in the
Woodpecker UI and add the secrets `vesta_url` and `vesta_token`.

## Apps created in Vesta (project `lab`, env `dev`, branch `main`, autoDeploy)

| App | Image | Git | Build | Exercised by |
|---|---|---|---|---|
| ci-docker | registry:5000/sample-dockerfile | none | none | CI → deploy API (Dockerfile) |
| ci-node | registry:5000/sample-node | none | none | CI → deploy API (buildpacks in CI) |
| ci-python | registry:5000/sample-python | none | none | CI → deploy API (buildpacks in CI) |
| hook-prebuilt | registry:5000/sample-dockerfile | lab/sample-dockerfile | none | webhook pins the short SHA that CI pushed |
| hook-dockerfile | registry:5000/hook-dockerfile | lab/sample-dockerfile | dockerfile | webhook → Vesta kaniko build |
| hook-nixpacks | registry:5000/hook-nixpacks | lab/sample-node | nixpacks | webhook → Vesta nixpacks build (no Dockerfile) |
| hook-buildpacks | registry:5000/hook-buildpacks | lab/sample-python | buildpacks | webhook → Vesta buildpacks build (no Dockerfile) |

## Test matrix

| # | What | How to run |
|---|---|---|
| 1 | Gitea Actions → deploy API (Dockerfile) | `setup/push.sh sample-dockerfile` |
| 1b | Gitea Actions → deploy API, no Dockerfile (buildpacks in CI) | `setup/push.sh sample-node`, `setup/push.sh sample-python` |
| 2 | Woodpecker → deploy API | woodpecker profile, then `setup/wire.sh actions sample-dockerfile off` and push |
| 3 | Gitea webhook → `/webhooks/gitea` | `setup/wire.sh hook sample-dockerfile gitea`, push |
| 4 | Gitea webhook → `/webhooks/github`, CI-pushed image | `setup/wire.sh hook sample-dockerfile github`, push |
| 5 | webhook → Vesta kaniko build | same hook as 4; read `hook-dockerfile` builds |
| 5a | webhook → Vesta nixpacks build | `setup/wire.sh hook sample-node github`, push |
| 5b | webhook → Vesta buildpacks build | `setup/wire.sh hook sample-python github`, push |
| 5c | manual build, no webhook | `setup/api.sh vesta POST /apps/hook-nixpacks/builds '{"environment":"dev","branch":"main"}'` |
| 6a | GitLab webhook path without GitLab (hand-written payload) | `setup/simulate-gitlab.sh` |
| 6 | GitLab connection + `/webhooks/gitlab/:id` | gitlab profile; create the connection in Vesta Settings; `wire`-equivalent hook in GitLab |
| 7 | GitLab CI → deploy API | gitlab profile; register the runner; push the samples to GitLab |
| 8 | unsigned webhook refused once `webhooks.allow_unsigned` is off | curl (see FINDINGS) |

## Where to look

Commands to check the result (`setup/api.sh vesta|gitea METHOD PATH [JSON]` adds the token):

- Webhook delivery: Gitea repo → Settings → Webhooks → Recent deliveries (request and
  response); Vesta's delivery log at `setup/api.sh vesta GET /webhook-deliveries` (admin).
- Builds: `setup/api.sh vesta GET /apps/<app>/builds`, `setup/api.sh vesta GET /apps/<app>/builds/<id>/logs`.
- What is deployed: `setup/api.sh vesta GET /apps/<app>` (the environment's image tag).
- CI runs: Gitea repo → Actions.
- Registry: `curl -s localhost:5050/v2/_catalog`, `curl -s localhost:5050/v2/<name>/tags/list`.

Results go in [FINDINGS.md](FINDINGS.md).

## Tear down

```
podman compose -f hack/gitops-lab/compose.yaml --profile woodpecker --profile gitlab down      # keep data
podman compose -f hack/gitops-lab/compose.yaml --profile woodpecker --profile gitlab down -v   # wipe data
rm hack/gitops-lab/.env
```
