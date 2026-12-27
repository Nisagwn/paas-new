# paas

[![CI](https://github.com/Nisagwn/paas-new/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Nisagwn/paas-new/actions/workflows/ci.yml)
· [Türkçe](README.md)

A small, Git-based platform as a service in the style of Vercel. Connect a repository and `git push`: every commit
becomes an immutable deployment with its own address. Written in Go, runs on Kubernetes (k3s). The web interface and the
detailed documentation are in Turkish.

![A push going from queued to live](docs/images/deploy-akisi.gif)

<sub>Recorded with sample data in the local dry-run mode, where builds and deployments are simulated.</sub>

## What it does

- **Builds without a Dockerfile.** Detects Node, Go, Python, Ruby, Java and static sites, and generates the Dockerfile.
  A Dockerfile in the repository takes precedence.
- **A preview per branch**, linked from the pull request, optionally with its own copy of the production database.
- **Rollback without a rebuild.** Production is only an alias, so going back moves a pointer.
- **Gradual releases.** A canary takes a share of the traffic and is rolled back if errors or latency get worse than
  production.
- **Workers, cron jobs and WebSocket servers** from the same image, declared in `paas.yaml`.
- **Managed PostgreSQL and Redis**, custom domains with automatic TLS, scale to zero, encrypted environment variables,
  a browser terminal, teams, plans and a CLI.

## How it works

![Architecture](docs/images/mimari-genel.svg)

One Go binary serves the API, the web interface and the GitHub webhook, and runs the workers and background loops.
PostgreSQL is both the source of truth and the job queue.

1. GitHub sends a signed push webhook, and the deployment is queued.
2. A worker fetches the commit by SHA, and BuildKit builds and pushes the image.
3. The worker creates the Kubernetes objects and waits until the pods are ready.
4. Only then do the production or preview addresses move to the new deployment.

A failed deployment therefore never receives production traffic.

## Design decisions

| Decision | Why |
|---|---|
| PostgreSQL as the queue (`FOR UPDATE SKIP LOCKED`, `LISTEN/NOTIFY`) | State and jobs change in one transaction, and there is no broker to run |
| Immutable deployments and movable aliases | Rollback and promotion need no new build |
| Leases with heartbeats | A crashed worker's job is taken over, and its late result cannot overwrite the new attempt |
| Aliases only move to a newer deployment | A slow older build cannot replace a newer release |
| Plain Kubernetes objects through client-go | No operator or custom resources of its own to install |

## Measurements

Taken on a laptop; methods and raw data are in [docs/MEASUREMENTS.md](docs/MEASUREMENTS.md) (Turkish).

| | |
|---|---|
| Code change, push to ready (local k3d cluster) | 8.9 s |
| Rollback API call on the cluster | 66–68 ms |
| Requests during a rollback (50 per second for 20 s) | 1,000 sent, 0 failed |
| 40 queued dry-run deployments, 1 worker and 8 workers | 64.5 s and 9.5 s |

## Try it locally

Needs Go 1.26 or later and Docker. No cluster is required in the dry-run mode.

```bash
git clone https://github.com/Nisagwn/paas-new.git && cd paas-new
docker compose up -d postgres
cp .env.example .env
go run ./cmd/paas        # http://localhost:8080, sign in with: dev-token-change-me
```

In a second terminal, create a project and simulate a push:

```bash
curl -s -H "Authorization: Bearer dev-token-change-me" \
  -d '{"name":"blog","repo":"nisagwn/blog"}' localhost:8080/api/apps
PAAS_GITHUB_WEBHOOK_SECRET=dev-webhook-secret scripts/push.sh nisagwn/blog main
```

Real builds on a local k3d cluster, tests, the GitHub App and the AWS setup (Terraform) are covered in the
[Turkish README](README.md).

## Known limits

- All projects share one build daemon. Builds are not strongly isolated from each other, so do not open sign-up to
  strangers as it is.
- It is designed for a single node and one control plane replica.
- It is not running publicly at the moment. The AWS installation was removed to save credits.
