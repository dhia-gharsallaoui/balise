<div align="center">

# Balise

**A knowledge base whose primary reader is an agent, not a person.**

[![Go 1.26](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![React 19](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)](https://react.dev)
[![Postgres 15](https://img.shields.io/badge/Postgres-15-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org)
[![MCP](https://img.shields.io/badge/MCP-7%20tools-6E56CF)](https://modelcontextprotocol.io)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

Your notes are markdown files in a git repo. Balise indexes them into Postgres, serves them to
AI agents over MCP with per-agent scoping, and gives you a web UI to review what the agents want
to change — before anything is written.

<img src="docs/media/tour.gif" alt="Asking 'cannot log in after group change' in plain words, opening the top matching page in the reader, then switching to the relation graph and zooming" width="800">

</div>

---

## Why

Agent memory is usually one long file that grows until it is mostly noise, or a vector store you
cannot read, edit, or reason about. Both fail the same way: you cannot tell what the agent knows,
you cannot correct it, and you cannot stop it from telling one client's secrets to another.

Balise takes the opposite position on all three.

|  |  |
|---|---|
| **You can read it** | Every page is markdown on disk. `git log` is the audit trail. Delete the database and `balise reindex` rebuilds it — Postgres holds nothing the vault does not. |
| **You can correct it** | Agents do not write to pages. They write *proposals*, and you accept, edit-then-accept, or reject. |
| **It cannot leak** | Scope is a compile-time boundary, not a convention. A scopeless query does not compile. |

## Propose, don't mutate

An agent found something and wants to add it. It does not touch the page — it files a proposal
with its evidence, and you decide.

<img src="docs/media/review.gif" alt="Accepting a proposal in the Review queue: the evidence and the current-versus-proposed claims are shown side by side, Accept is pressed, and the queue advances to the next proposal" width="800">

<sup>Still frame, if the GIF does not play: [light](docs/media/review.png) · [dark](docs/media/review-dark.png)</sup>

Accepting commits to git as `agent:compile`. Editing before you accept records that the wording
changed, so **proposal → your edit → commit** stays traceable. Nothing an LLM produces reaches a
page without someone saying yes.

---

## Quickstart

Fastest way to see it running, with no data of your own:

```bash
git clone https://github.com/dhia-gharsallaoui/balise.git && cd balise
docker compose up -d    # Postgres on :5433
make demo DSN=postgresql://balise:balise@localhost:5433/balise
```

Already have Postgres on 5432? Then `make demo` alone is enough. The compose file
deliberately publishes **5433** so it cannot collide with a system instance.

`make demo` builds a small fictional vault, indexes it into its own database schema, and prints
the exact command to start the app against it. It never touches your own vault or index, and it
is generated deterministically — rerunning it reproduces the same pages, claims and git history
byte for byte.

<table>
<tr>
<td width="50%"><img src="docs/media/home.png" alt="The Home screen: a greeting and one-line summary, four claim proposals waiting for a decision grouped by scope, one lint finding needing attention, and a timeline of recently changed pages"></td>
<td width="50%"><img src="docs/media/knowledge.png" alt="The Knowledge screen: a space tree with per-space page counts on the left and pages grouped by type, each row marked with its type colour"></td>
</tr>
<tr>
<td><img src="docs/media/graph.png" alt="The relation graph: one dashed box per scope holding its pages as nodes coloured by type, relations as edges, and a legend of types and relation kinds above"></td>
<td><img src="docs/media/reader.png" alt="A page open in the reading view: numbered claims above the body text, relations and backlinks below it, and owner, scope and tags in a side column"></td>
</tr>
</table>

Dark mode is a first-class theme, not an inversion —
[Home](docs/media/home-dark.png) · [Knowledge](docs/media/knowledge-dark.png) ·
[Graph](docs/media/graph-dark.png) · [Review](docs/media/review-dark.png).

### Against your own data

```bash
cp .env.example .env          # set BALISE_PASSWORD
docker compose up -d          # Postgres on :5433, or bring your own
./bin/balise init ~/my-vault  # a git repo with the expected layout
make up VAULT=~/my-vault DSN=postgresql://balise:balise@localhost:5433/balise
```

Open **http://localhost:5173**. Then `make status`, `make logs`, `make down`, `make test`.

`make up` starts the API on `127.0.0.1:8099` and the UI on `127.0.0.1:5173`. Vite proxies `/api`
over loopback, so **only one port is ever exposed** and requests stay same-origin.

### What a page looks like

```markdown
---
type: gotcha
scope: work
title: Apply Cognitive Services changes with -parallelism=1
tags: [vendor/azure, layer/iac]
claims:
  - text: Concurrent deployment PUTs return 409 RequestConflict
    status: active
---

Three deployments in parallel failed; the same three serialized succeeded.
```

Eight types ship by default — `state`, `decision`, `gotcha`, `procedure`, `issue`, `incident`,
`note`, `memory` — each with its own fields and staleness rule. They are YAML in
`defaults/types/`, not code; add your own.

---

## Giving an agent access

Mint a token scoped to exactly what that agent should see:

```bash
./bin/balise token create my-assistant --scopes work,client-acme --capabilities read,remember,propose
```

The token is printed once. Point Claude Code at it over stdio:

```json
{
  "mcpServers": {
    "balise": {
      "command": "/path/to/balise",
      "args": ["mcp", "--stdio", "/path/to/vault"],
      "env": { "BALISE_MCP_TOKEN": "<the token>" }
    }
  }
}
```

Use the env var rather than `--token`: a flag value is visible to any process via `ps` and lands
in shell history.

| Tool | What it does |
|---|---|
| `context` | Assembles a context pack to a token budget. Oversize pages come back in `unloaded[]` with a reason rather than silently truncated. |
| `search` | Claim-level search across the token's scopes. Reports `coverage: ok\|low`. |
| `pages` | Lists pages by type, with optional scope, tags, status. |
| `fetch` | One page with its claims, by scope and slug. |
| `related` | Relations for a page, grouped by role, depth-clamped. |
| `remember` | Appends to the agent's own memory file, searchable after the next reindex. Needs the `remember` capability. |
| `propose` | Proposes claims for an existing page, or a new page, into the Review queue. Needs the `propose` capability. Nothing changes until a human accepts it. |

Every call writes one audit row — **including refusals**. The Agents screen shows which spaces
each agent may read, what it actually did, and distinguishes a refused read from a successful one.

### Teaching the agent to use it

Connecting the server is half of it. An agent with these tools available will read when you
ask it to and otherwise ignore them — so the vault only ever grows when *you* feed it.

[`skill/SKILL.md`](skill/SKILL.md) closes that loop. It gives the agent two habits: call
`context` before answering anything about these systems, and offer to record whatever it
establishes that is durable and not already there: `propose` it when it is verified and the
agent knows which page it belongs on, `remember` it otherwise. `balise compile propose-pages`
later files remembered notes into proposals too, so either way a human reviews it. It also tells it what is *not* worth
writing — anything already there, anything true for ten minutes, anything it inferred but did
not verify — and that a client's detail belongs in that client's scope and nowhere else.

```bash
mkdir -p ~/.claude/skills/balise
ln -s "$PWD/skill/SKILL.md" ~/.claude/skills/balise/SKILL.md
```

It is one plain markdown file with YAML frontmatter, which is the format Claude Code, Codex
and OpenCode all read — nothing in it is specific to one host. See
[`skill/README.md`](skill/README.md) for per-host paths and what is worth tuning.

**Mint the token with `remember` and `propose`, not just `read`.** An agent following this
skill with a read-only token will be refused every time it tries to record something, which
looks like the skill misbehaving and is really the token being too narrow.

## Architecture

```mermaid
flowchart TD
    V["markdown vault<br/><i>git — source of truth</i>"] --> I[indexer]
    I --> P[("Postgres<br/><i>derived, rebuildable</i>")]
    P --> A["REST /api<br/><i>session cookie · 1 owner</i>"]
    P --> M["MCP /mcp<br/><i>bearer tokens · N agents</i>"]
    A --> U[React web UI]
    M --> G[agents]
    G -. proposals .-> R["review/"]
    R -. you accept .-> V
```

Go 1.26 · pgx · go-git · goldmark · Postgres 15 (ltree, pg_trgm, unaccent) · React 19 · Vite ·
TypeScript

`internal/store/queries.go` is the only file containing SQL. The indexer is idempotent:
reindexing an unchanged vault changes nothing, and a malformed page produces a lint finding
rather than an error.

## Configuration

`defaults/` declares types, facets, spaces and tenants. Three files name real tenants and are
**not tracked**:

```
defaults/tenants.yaml          defaults/tenants.example.yaml
defaults/spaces.yaml           defaults/spaces.example.yaml
defaults/facets/customer.yaml  defaults/facets/customer.example.yaml
```

The loader falls back to the `.example` sibling when the real file is absent, so a fresh clone
runs out of the box. Copy and edit when you are ready.

The Settings screen shows what the registry currently declares, and which agents can read each
space — the same scopes that gate `/mcp`:

<img src="docs/media/settings.png" alt="The Settings screen listing each page type with its fields, staleness rule and live page count, the tag facets in use, and the relation kinds present in the vault" width="830">

### Semantic search

Search is lexical by default: Postgres full-text and trigram, fused with reciprocal rank
fusion. That matches *words*. A question asked in different vocabulary than the vault uses
can miss content that is genuinely there.

Setting `BALISE_EMBED_MODEL` adds a semantic signal to the same fusion, so plain-language
questions find the right claims:

```bash
export BALISE_EMBED_MODEL=sentence-transformers/all-MiniLM-L6-v2
make demo EMBED_MODEL="$BALISE_EMBED_MODEL" DSN=postgresql://balise:balise@localhost:5433/balise
```

Embedding runs in-process through [rembed](https://github.com/rostamlabs/rembed) — pure Go,
no cgo, no ONNX runtime, no external service, no API key. The weights (87MB) download once
into a local cache on first use, and nothing is fetched unless you set the variable.

Set it for **both** indexing and serving. `balise reindex` embeds the claims; `balise serve`
and `balise mcp` embed your query at query time. An index built with embeddings but served by
a process without the model silently falls back to lexical — so every command prints
`semantic search: on` or `semantic search: off` at startup.

### Exposing beyond loopback

`make expose` binds the UI to every interface for port-forwarding. The API **refuses to start**
on a non-loopback address unless `BALISE_PASSWORD` is set — by design, so that hole cannot reopen
because a flag was forgotten.

There is no TLS here. Over plain HTTP the password crosses the wire in the clear; put this behind
SSH, a tunnel, or a firewall rule.

### Sign-in with OpenID Connect

Off by default: agents present a token from `balise token create`, and no identity provider is
needed. Set `BALISE_OIDC_ISSUER` and `/mcp` also accepts access tokens from that one issuer. Static
tokens keep working beside them.

A token must be signed by the issuer, unexpired, and carry the configured audience. The audience must
be the API's own identifier, distinct from the sign-in client's id: otherwise an ID token would pass
as an access token, so with the front on Balise refuses to start when they are equal. The caller's
scopes are the entries of one claim that start with a prefix, prefix removed: with the defaults,
`Balise.Scope.work` in `roles` grants the scope `work`. A caller with no such entry gets a 403. Its
capabilities are `read`, `remember` and `propose`. A service that gets a token from the same issuer
without a browser works the same way.

| Setting | Meaning |
|---|---|
| `BALISE_OIDC_ISSUER` | The issuer URL, `https://` unless its host is loopback; the endpoints it publishes follow the same rule. Its discovery document must be reachable at start. |
| `BALISE_OIDC_AUDIENCE` | The audience a token must carry. Required with an issuer. |
| `BALISE_OIDC_SCOPES_CLAIM` | The claim listing scopes (default `roles`), an array or a space-separated string. |
| `BALISE_OIDC_SCOPE_PREFIX` | The prefix marking a scope in it (default `Balise.Scope.`). |
| `BALISE_OIDC_NAME_CLAIMS` | Claims that name the caller, first present wins (default `preferred_username,email,azp,sub`). |
| `BALISE_PUBLIC_URL` | This server's external address, scheme and host only. `https://` unless it is loopback. |
| `BALISE_OIDC_FRONT` | `true` or `1` turns the sign-in front on; `false`, `0` or unset leaves it off. |
| `BALISE_OIDC_CLIENT_ID` | The front's public client, registered at the issuer with loopback redirects. Clients must use an explicit port. |
| `BALISE_OIDC_SCOPE` | The scope the front requests; `offline_access` is added. |
| `BALISE_OIDC_RATE_LIMIT` | Sign-in requests per minute per client address (default 30, up to 100000). Raise it behind a reverse proxy, where all callers share the proxy's address. |

Each has a `balise serve` flag of the same name (`--oidc-issuer`, `--public-url`, ...).

There are two modes:

- **Validation only.** Balise checks tokens, and with `BALISE_PUBLIC_URL` set its metadata sends
  clients to the issuer to sign in. Use it when the issuer supports what MCP clients need, such as
  client registration.
- **With the front.** Balise serves the authorization endpoints itself and passes them through to
  the issuer, with the client id and scope fixed. Clients need only the `/mcp` address. Balise
  issues no token of its own and stores nothing. It needs the client id, scope and public URL.

The front answers 429 beyond that rate, counted separately for registrations and token requests, or
beyond 16 token requests in flight. The address is the TCP peer's; forwarding headers are ignored.

A caller is named by its claim, lower-cased, with any character outside `a-z 0-9 . _ @ -` replaced by
`-`, plus six characters derived from the issuer and the token's `sub`, as in
`alice@example.com-1a2b3c`. Two people with the same name claim therefore get separate memory folders.

## CLI

```
balise init <vault>                       create an empty vault
balise import <vault> --corpus D          import a Claude Code memory directory
balise reindex <vault>                    rebuild the index from the vault
balise serve <vault>                      REST API + MCP endpoint (+ web UI with --web)
balise mcp <vault> --stdio                standalone stdio MCP session
balise token create|list|revoke <name>    manage agent tokens
balise compile extract-claims <vault>     propose claims for pages missing them
```

`--dsn` (or `BALISE_DSN`) applies to all of them.

Commands that read the registry also take `--defaults`. When it is not given they look
inside the vault, then beside it, then fall back to the copy embedded in the binary — the
working directory is never consulted, which is what lets an MCP host spawn `balise` from
anywhere. Every run prints which one it picked, on stderr:

```
defaults: built into this binary (embedded; pass --defaults to use your own)
```

If you are editing `defaults/` in a checkout, pass `--defaults ./defaults` or that line will
tell you your edits were ignored.

## Container image

The `Dockerfile` builds an image with the `balise` binary as its entrypoint, the built web UI,
`git` and `ssh`, and the `all-MiniLM-L6-v2` embedding model baked in, so it needs no network at
start. It runs as uid 65532.

```bash
docker run -v "$PWD/vault:/vault" -e BALISE_DSN -e BALISE_PASSWORD -p 8080:8080 \
  ghcr.io/dhia-gharsallaoui/balise serve /vault --addr 0.0.0.0:8080
```

That one process answers the UI at `/`, the API at `/api` and MCP at `/mcp`. The UI comes from
`balise serve --web <dir>` (env `BALISE_WEB_DIR`, preset to `/srv/web` in the image), which serves
a built `web/dist`; without it `serve` answers only `/api` and `/mcp`. How the vault is cloned,
reindexed and pushed is up to your deployment.

Do not override `BALISE_EMBED_MODEL` (preset to the baked-in model path); the bare model id makes
it download from huggingface.co on every load.

Images are published to `ghcr.io/dhia-gharsallaoui/balise` by `.github/workflows/image.yml`,
tagged `sha-<commit>`, `main`, and the version on a `v*` tag. Pin by digest.

## Testing

```bash
make test
```

Go tests run with `-race`. The e2e suite drives a real browser against a real backend and a real
Postgres; acceptance tests needing a seed corpus skip cleanly when `BALISE_ACCEPTANCE_CORPUS` is
unset.

The screenshots and GIFs above are regenerated from the demo vault by
`node web/tools/capture-media.mjs`, so they cannot drift from the UI without someone noticing.

## License

MIT — see [LICENSE](LICENSE).
