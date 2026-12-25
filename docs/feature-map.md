# Feature map

What GitHub has, and what happens to each part of it here.

**Place** says where a feature lives:

- **Core**: always there. The host doesn't make sense without it.
- **Component `name`**: can be switched on or off for the instance under
  `[components]` in the configuration. A component that is off has no tab, no
  API routes and no background work.
- **Left out**: not planned, with the reason.

**State** is kept honest: `done` works and is tested, `partial` works but has
listed gaps, `planned` has no working code yet.

## Git and repositories

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Git over HTTPS (protocol v2) | Core | planned | |
| Git over SSH | Component `ssh` | planned | Built-in server, no system user or `authorized_keys` file |
| SHA-1 and SHA-256 repositories | Core | planned | Chosen per repository, with an instance default |
| Converting a repository's object format | Core | planned | GitHub can't. Old IDs keep resolving |
| Classic and post-quantum SSH keys, security keys | Core | planned | |
| Deploy keys | Core | planned | |
| Large file storage (LFS) | Component `lfs` | planned | Batch API and locks |
| Browsing, history, blame, raw files, archives | Core | planned | |
| Editing, uploading and deleting files on the web | Core | planned | |
| Branches, tags, comparing | Core | planned | |
| Forks and syncing a fork | Core | planned | |
| Templates, transfer, rename with redirects, archive, delete | Core | planned | |
| Topics, languages, licence detection, README, code owners | Core | planned | |
| Branch protection | Core | planned | Classic API kept, stored as a ruleset |
| Rulesets, repository and organisation | Core | planned | |
| Mirrors, pull and push | Component `mirrors` | planned | GitHub dropped pull mirrors |
| Signed commits and tags: SSH, OpenPGP | Core | planned | S/MIME is recognised, not checked |
| Autolinks | Core | planned | |
| Custom properties | Core | planned | |
| Repository activity log and insights | Component `insights` | planned | |
| Traffic counts | Component `insights` | planned | Clones and views only |
| Codespaces, web IDE | Left out | | A hosted development machine is a product of its own |

## Working together

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Issues, comments, timeline, reactions, lock, pin, transfer | Component `issues` | planned | |
| Labels, milestones, assignees | Core | planned | Shared by issues and pull requests |
| Issue types, sub-issues, blocked-by, relates-to | Component `issues` | planned | |
| Typed issue fields | Component `issues` | planned | |
| Issue and pull request templates and forms | Core | planned | |
| Pull requests: draft, reviews, threads, suggestions, code owners | Component `pulls` | planned | |
| Merge commit, squash, rebase, auto-merge, update branch, revert | Component `pulls` | planned | |
| Stacked pull requests | Component `pulls` | planned | |
| Merge queue | Component `merge_queue` | planned | |
| Comparing versions of a pull request after a force push | Component `pulls` | planned | GitHub can't |
| Commit comments | Core | planned | |
| Discussions | Component `discussions` | planned | |
| Projects: tables, boards, fields | Component `projects` | planned | |
| Wikis | Component `wiki` | planned | A git repository, as on GitHub |
| Snippets (gists) | Component `snippets` | planned | API keeps the `/gists` paths |
| Stars, follows, activity feed | Component `social` | planned | |
| Watching and notifications | Core | planned | Inbox always, mail when a mail server is set |
| Search: repositories, issues, code, commits, users | Core | planned | |
| Mentions, references, closing keywords | Core | planned | |
| Saved replies, blocking, interaction limits | Core | planned | |
| Noodles (shared planning workspace) | Left out | | Preview product built around Copilot |
| Sponsors | Left out | | Handling money doesn't belong in a git host |
| Marketplace, classroom, education, campaigns | Left out | | Commercial or programme-specific |

## Accounts and access

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Password login, two-factor codes, recovery codes | Core | planned | |
| Passkeys | Core | planned | |
| Login with an outside provider (OpenID Connect) | Component `oidc_login` | planned | |
| Open registration, invitations, approval | Core | planned | Setting: open, approval, closed |
| Organisations, teams, nested teams, five repository roles | Component `orgs` | planned | |
| Personal tokens with scopes, tokens limited to repositories | Core | planned | |
| OAuth apps, device flow | Component `apps` | planned | Needed for `gh auth login` in a browser |
| Installable apps with short-lived tokens | Component `apps` | planned | |
| Audit log | Core | planned | |
| SAML, SCIM, managed users | Left out for now | | OpenID Connect covers self-hosted needs |
| Enterprises above organisations | Left out | | The instance is the enterprise |
| Plans, billing, usage charges | Left out | | Nothing is sold here |

## Automation

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| REST API | Core | planned | Coverage is measured against the public description |
| GraphQL API | Component `graphql` | planned | What `gh` and common tools use |
| Webhooks, delivery log, redelivery | Component `webhooks` | planned | |
| Commit statuses, check suites and runs | Core | planned | |
| CI: workflows, runs, logs, artifacts, caches, secrets | Component `ci` | planned | Reads existing workflow files |
| Matrix, reusable workflows, composite, script and container actions | Component `ci` | planned | |
| Background and parallel steps | Component `ci` | planned | |
| Runners: own machine, container, E2B, Vercel Sandbox | Component `ci` | planned | |
| Environments and deployments | Component `ci` | planned | |
| Signed identity tokens for cloud login (OIDC) | Component `ci` | planned | |
| Artifact attestations | Left out for now | | Depends on a public transparency log |
| Hosted runner fleets, runner images | Left out | | |

## Publishing

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Releases, assets, generated notes, immutable releases | Component `releases` | planned | |
| Packages: containers, npm, Maven, NuGet, RubyGems | Component `packages` | planned | Each format has its own switch |
| Packages: PyPI, Cargo, Go, generic files | Component `packages` | planned | GitHub doesn't have these |
| Pages with custom domains | Component `pages` | planned | |

## Security

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Secret scanning and push protection | Component `secret_scanning` | planned | |
| Dependency graph and SBOM export | Component `dependencies` | planned | |
| Vulnerable dependency alerts | Component `dependencies` | planned | Uses the public OSV database |
| Automatic update pull requests | Left out for now | | Renovate works against the API |
| Code scanning alerts from SARIF uploads | Component `code_scanning` | planned | Bring your own analyser |
| Built-in code analysis | Left out | | CodeQL's licence doesn't allow it |
| Security advisories, private reports | Component `advisories` | planned | |

## Beyond GitHub

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Federation between instances | Component `federation` | planned | |
| Import from GitHub | Component `import` | planned | Code, issues, pull requests, reviews, releases, labels, milestones, wiki |
| Instance name, logo and colours | Core | planned | |
| One program, SQLite or PostgreSQL | Core | planned | |
| `merg` command line | Core | planned | Same commands and flags as `gh` |

## AI, off unless you ask for it

There is no assistant here, and none of the pages push one. There is one switch,
`[ai] enabled`, which is off by default and turns off everything in this section
at once. With it off, nothing in the interface mentions AI.

| Part | How it works here | State |
| --- | --- | --- |
| Reviewer for pull requests | A repository turns it on and picks an existing coding agent. It leaves comments, never an approval | planned |
| Triage help for issues | The same agent suggests labels and likely duplicates when someone asks for it | planned |

The server has no agent of its own. It runs the command line of an existing
coding agent, or sends the diff to a model endpoint that you configure.

Pull requests hold text that strangers wrote, so the reviewer runs with nothing
to misuse: no secrets, no push rights and no token for the API. It gets the diff
and the files, and returns text. The server turns that text into plain review
comments, and can't be made to approve, merge or push from it.

When a review runs, the changed code and the files around it go to whatever the
configured agent talks to. That is a company's servers for a hosted model, or
your own machine for a local one. The settings page says so next to the switch.
