# GitOps lab findings, 2026-12-24

Tested: the Vesta API built from this working tree, on port 8092, against `kind-local-cluster`
(arm64), with Gitea 28.5.0 + Gitea Actions and a plain-HTTP registry. The tests ran on unchanged
Vesta code; bugs 1 to 8 were fixed afterwards (see below).
The operator is whichever version was already installed in the cluster; it was not checked.

**Seen** means it happened in the lab. **Read** means it follows from the code but was not run.

## Fixed since: bugs 1 and 1b

Webhooks now read each project's own environments, and edit, delete and quota calls leave
another project's record alone ([environment_records.go](../../api/internal/handlers/environment_records.go)).
No record is renamed and the deploy API is unchanged. Rechecked in the lab: `lab/dev` clashed
with the `test` project's `dev`, was ignored before, and now deploys on push.

Still open: a project that lost the name clash has no record, so it has no quota of its own
(the API now answers 409 instead of changing the other project's).

## Fixed since: bugs 2 and 3

- **Webhook log (2):** every delivery is now saved, including refused and ignored ones. As it
  now fills up, bodies over 25 MB are refused, payloads over 64 KB are not kept, and only the
  newest 5,000 entries from the last 30 days are. A delivery accepted without a signature keeps
  its "unsigned" mark after it is processed.
- **Build status (3):** builds show as `running` with a start time. A finished build can't change
  status again: a cancelled one used to become "failed: timed out" half an hour later.
- Failed writes to either are logged.

Rechecked in the lab with Gitea and simulated GitLab deliveries, and a build that was started
and cancelled.

## Fixed since: bugs 4 to 8

- **API restart during a build (6):** at startup the API picks up every unfinished build, deploys
  it if it succeeded and records the outcome ([build_watch.go](../../api/internal/services/build_watch.go)).
  It does not deploy over a newer build, deploy, rollback or scheduled deploy. Builds lost to
  restarts long ago are closed as failed, without deploying or notifying.
- **GitLab and Bitbucket credentials (4):** builds clone with the app's own connection, or the one
  matching its git server. A token is never sent to a different server than its connection's.
  Covered by tests only: no private repository was cloned.
- **Registry with a port (5):** the tag is now read correctly.
- **Hidden build errors (8):** build logs include the preparation step. A build that is still
  starting answers with what it is waiting for instead of a 500.
- **Wrong label (7):** webhook builds are labelled with the provider that sent them.

Lab restart checks: a build still running was picked up again after a restart, and a build that
finished while the API was down was recorded as successful and its tag set on the app at the next
start. Its pod runs since the kind node was allowed to pull from the lab's plain-HTTP registry.

## Bugs, worst first

| # | Problem | Effect | Evidence |
|---|---|---|---|
| 1 | Environments are stored under their bare name (`dev`) in one namespace shared by all projects. A second project's `dev` fails to save, and the error is only logged ([environments.go:85-106](../../api/internal/handlers/environments.go)). | The API answers 201, but pushes never deploy that project: "no matching project". | **Seen.** The same push worked once the environment had a unique name. |
| 1b | Delete, update and quota calls use the same bare name with no project check ([environments.go:192, 270](../../api/internal/handlers/environments.go), [quotas.go:24, 64](../../api/internal/handlers/quotas.go)). | Deleting `dev` in one project removes the record another project's `dev` relies on, which stops its auto-deploy. | Read |
| 2 | Webhook deliveries are never saved: the insert sends NULL for `apps_triggered`, which is NOT NULL, and the error is dropped ([webhooks.go:75](../../api/internal/handlers/webhooks.go), [webhook_deliveries.go:38](../../api/internal/db/webhook_deliveries.go)). | The webhook log is always empty, for every provider, so failures like #1 can't be diagnosed. | **Seen** in the Postgres log |
| 3 | Marking a build `running` passes 3 values to a 2-parameter query; the error is dropped ([builds.go:75-83](../../api/internal/db/builds.go)). | Builds stay `pending` until they finish, with no start time. | **Seen**: 4 of 4 builds |
| 4 | Builds look up git credentials with a blank connection ([builder.go:709-711](../../api/internal/services/builder.go)), so a GitLab connection's token is never found. | Private GitLab repos can't be cloned unless the app has its own token secret. | Read |
| 5 | The image tag is taken after the first `:` ([builder.go:552](../../api/internal/services/builder.go)). `registry:5000/app:abc` gives `5000/app:abc`. | A successful build then deploys a broken tag, for any registry with a port. | Expression run on its own; no full build |
| 6 | Build progress is tracked only in memory ([builder.go:201](../../api/internal/services/builder.go)); nothing picks it up again at startup. | If the API restarts mid-build, the build never completes in Vesta and is not deployed. | Read |
| 7 | Every webhook build is labelled `webhook:github` ([webhooks.go:277](../../api/internal/handlers/webhooks.go)). | Wrong audit trail. | **Seen** on a GitLab-format push |
| 8 | For nixpacks builds, cloning happens in an init container, but the logs endpoint reads only the `build` container. | When the clone or detection step fails, the logs request returns 500 and the reason is never shown. | **Seen** on `hook-nixpacks` |
| 9 | Creating an app that already exists returns 500, not 409. | Scripts can't tell "exists" from "broken". | **Seen** |
| 10 | "Require approval" is stored, but no backend code checks it. | An environment with auto-deploy on deploys without approval. | Read |
| 11 | A build is named after its app and commit, so building the same commit again within an hour fails with "already exists". | Redelivered webhooks and retries don't rebuild. | **Seen** on `gl-dockerfile` |

## Gaps

| Gap | Evidence |
|---|---|
| Gitea/Forgejo is accepted as a provider value but not implemented. `/webhooks/gitea` answers 200 and does nothing, so Gitea shows a successful delivery. `/webhooks/github` refuses Gitea with 403: no secret can be set without a GitHub App. | **Seen** |
| Builds clone over HTTPS only. A plain-HTTP git server fails: `server gave HTTP response to HTTPS client`. | **Seen** (kaniko); read for the other two |
| The buildpacks builder `gcr.io/buildpacks/builder:google-22` is published for a single architecture, believed to be amd64, so it should not run on arm64 nodes. | Manifest checked; not run |
| Webhooks are never registered on the git server for you. | Read |
| PR preview environments: `autoDeployPRs` is stored but nothing uses it. | Read |

At the time of testing, no test covered webhook dispatch, saving deliveries, build status
updates, or what happens after a build ends. All are covered now.

## Test results

| # | Test | Result |
|---|---|---|
| 1 | Gitea Actions → deploy API, Dockerfile | **Pass** up to the image pull: built, pushed, deploy accepted, new tag set |
| 1b | Same, no Dockerfile (Node, Python; buildpacks in CI) | **Not finished**: Python was detected with no Dockerfile and is building; Node is queued behind it. Both wait on a slow runtime download. |
| 2 | Woodpecker → deploy API | Not run: needs a browser login |
| 3 | Gitea webhook → `/webhooks/gitea` | **Fail**: 200, nothing happens |
| 4 | Gitea webhook → `/webhooks/github` | **Fail**: 403 |
| 5 | Vesta build with a Dockerfile, started by hand | **Fail**: HTTPS-only clone |
| 5a | Vesta build with nixpacks | **Fail** in the clone/generate step. Cause confirmed once bug 8 was fixed: the HTTPS-only clone. |
| 5b | Vesta build with buildpacks | **Not finished**: still downloading its builder image |
| 6 | GitLab webhook | **Pass, simulated**: a hand-written GitLab push started a build and updated a prebuilt app, once #1 was worked around. Wrong token gets 403. GitLab itself was not run, so its API is untested. |
| 7 | GitLab CI → deploy API | Not run: GitLab needs about 4 GB |
| 8 | Unsigned webhook on a fresh install | **Pass**: 403 |

## Apps running, second round

After the node was allowed to pull over plain HTTP ([setup/kind-registry.md](setup/kind-registry.md)):

| App | Path | Result |
|---|---|---|
| `ci-docker` | Push, Gitea Actions builds the Dockerfile, deploy API | **Running** the pushed commit |
| `ci-python` | Same, no Dockerfile (buildpacks in CI) | **Running** the pushed commit |
| `ci-node` | Same, no Dockerfile (buildpacks in CI) | **Running** the pushed commit. It crashed at first: the sample had no `package-lock.json`, without which the Heroku builder installs nothing. |
| `restart-test` | Vesta builds a public GitHub repo from its Dockerfile, started by hand | **Running** |
| `np-node` | Vesta builds a public GitHub repo with nixpacks, no Dockerfile, started by hand | **Running** |
| `gl-prebuilt` | Simulated GitLab push pins the commit's image tag | **Running** |

These replace the unfinished results for 1 and 1b above. Not proven: a webhook push that makes
Vesta build and then run the result in one go, private repositories, and Vesta's own buildpacks
builds.

## Not Vesta problems

- Gitea needs the Vesta address allowlisted before it will send webhooks to a private IP.
- ghcr.io, GitHub releases and data.forgejo.org were very slow from this network, hence Gitea
  instead of Forgejo and buildpacks instead of nixpacks in CI.
- "Could not report build status" in the API log: the API runs on the Mac, which can't resolve
  the name `gitea`.
