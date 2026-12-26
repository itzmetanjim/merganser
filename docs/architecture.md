# Architecture

## In one picture

```
 git / ssh ─┐                       ┌─ git (repositories on disk)
 browser ───┤   one Go program      ├─ SQLite or PostgreSQL
 API ───────┤   internal/core  ─────┼─ files or an S3 bucket
 merg, gh ──┘   (all the rules)     └─ job queue (in the database)
                     │
              events ├─ webhooks, notifications, feed
                     ├─ CI ── runners: this machine, containers, E2B, Vercel, Modal, Daytona
                     ├─ sites, packages, scanning
                     ├─ federation ── other instances
                     └─ reviews ── an outside coding agent, if switched on
```

## Choices

**Go, one binary.** The server, the runner, the git hooks and the admin
commands are one program, `merganser`. The command line `merg` is a second one.
No runtime, no language server, no Redis. The database driver is pure Go, so
there is no C compiler in the build either.

**The real git does git.** Pack negotiation, storage, merging and diffing are
done by the installed `git` (2.40 or newer). It supports both object formats
completely, and writing a second implementation of either would be where the
bugs come from. A small pool of long-running `git cat-file` processes keeps
reads quick. Merges use `git merge-tree`, so there is never a checkout on the
server.

**An object ID is not 40 characters.** `internal/oid` holds the only knowledge
of hash lengths. An ID is an opaque lower-case hex string whose algorithm comes
from its repository, never from its length. Database columns are plain text,
routes and Markdown references accept both lengths, all-zero IDs are made for
the repository's algorithm, and every end-to-end test runs once per format.

**One set of rules, four doors.** The web pages, REST, GraphQL and git
transport all call `internal/core`, which checks permissions, writes the
database and emits events. No handler writes tables by itself.

**SQLite by default, PostgreSQL when you outgrow it.** The same SQL runs on
both. Times are whole seconds in UTC, as in the API.

**Pages are HTML from the server.** Every page works without JavaScript. A
small script adds menus, live logs, keyboard shortcuts and previews.

**Components are real switches.** A component registers its routes, tabs, event
handlers and background jobs. Off means they aren't registered at all, so an
instance that doesn't use CI doesn't pay for it.

**External services are adapters.** Blobs go to a directory or an S3 bucket.
CI jobs run on this machine, in containers, or in an E2B, Vercel, Modal or Daytona sandbox. In
a sandbox the same runner program is started for one job and calls home, so
every place runs jobs the same way.

## Names and compatibility

The product isn't named after GitHub and neither are its parts. The instance
name comes from the configuration and is what pages, mails, API texts and the
command line show.

Some names are part of a protocol that existing programs speak. They are kept
exactly, and only there:

| Name | Why it stays | Neutral name here |
| --- | --- | --- |
| `X-GitHub-Event`, `X-GitHub-Delivery`, `X-Hub-Signature-256` | Webhook receivers read them | `X-Forge-Event`, `X-Forge-Delivery`, `X-Forge-Signature-256` are sent too |
| `X-GitHub-Request-Id`, `X-GitHub-Api-Version`, `X-GitHub-Media-Type` | Clients log or send them | |
| `application/vnd.github+json` and relatives | Octokit and `gh` ask for them | `application/json` works |
| `/api/v3`, `/api/graphql` | Where clients look on a self-hosted server | |
| `.github/` in a repository | Workflows, templates and code owners live there | `.forge/` is read first |
| `GITHUB_*` variables, `github` in expressions | Third-party CI steps read them | `FORGE_*` and `forge` hold the same values |
| `/gists` API paths | `gh gist` uses them | The feature is called snippets |
| `/actions` API paths | `gh run` and `gh workflow` use them | The feature is called workflows |

The interface keeps GitHub's arrangement, so people find things where they
expect them: owner and repository at the top, the same tabs in the same order,
the same places for the sidebar, the merge box and settings. The look, icons,
words and artwork are our own. Icons are drawn for this project or come from
Lucide (ISC licence).
