# Feature map

What GitHub has, and what happens to each part of it here.

**Place** says where a feature lives:

- **Core**: always there. The host doesn't make sense without it.
- **Component `name`**: can be switched on or off for the instance under
  `[components]` in the configuration. A component that is off has no tab, no
  API routes and no background work.
- **Left out**: not planned, with the reason.

**State** is kept honest. `done` works and has tests. `partial` works, with the
gaps in the notes. Notes also say what was only tried against a stand-in.

## Git and repositories

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Git over HTTPS (protocol v2) | Core | done | With a token. An account password is refused on purpose |
| Git over SSH | Component `ssh` | done | Built-in server, no system user or `authorized_keys` file |
| SHA-1 and SHA-256 repositories | Core | done | Chosen per repository, with an instance default |
| Converting a repository's object format | Core | done | GitHub can't. Old IDs keep resolving |
| Classic and post-quantum SSH keys, security keys | Core | done | Ed25519, ECDSA, RSA, security keys, ML-DSA-44 + Ed25519, certificates of a host key |
| Deploy keys | Core | done | |
| Large file storage (LFS) | Component `lfs` | done | Batch API and locks |
| Browsing, history, blame, raw files, archives | Core | done | |
| Editing, uploading and deleting files on the web | Core | done | |
| Branches, tags, comparing | Core | done | |
| Forks and syncing a fork | Core | done | |
| Templates, transfer, rename with redirects, archive, delete | Core | done | |
| Topics, languages, licence detection, README, code owners | Core | done | |
| Branch protection | Core | done | Classic API kept, stored as a ruleset |
| Rulesets, repository and organisation | Core | done | |
| Mirrors, pull and push | Component `mirrors` | done | GitHub dropped pull mirrors |
| Signed commits and tags: SSH, OpenPGP | Core | done | S/MIME is recognised, not checked |
| Autolinks | Core | done | |
| Custom properties | Core | done | |
| Repository activity log and insights | Component `insights` | done | |
| Traffic counts | Component `insights` | done | Clones and views only |
| Codespaces, web IDE | Left out | | A hosted development machine is a product of its own |

## Working together

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Issues, comments, timeline, reactions, lock, pin, transfer | Component `issues` | done | |
| Labels, milestones, assignees | Core | done | Shared by issues and pull requests |
| Issue types, sub-issues, blocked-by, relates-to | Component `issues` | done | |
| Typed issue fields | Component `issues` | done | |
| Issue and pull request templates and forms | Core | done | |
| Pull requests: draft, reviews, threads, suggestions, code owners | Component `pulls` | done | |
| Merge commit, squash, rebase, auto-merge, update branch, revert | Component `pulls` | done | |
| Stacked pull requests | Component `pulls` | done | |
| Merge queue | Component `merge_queue` | done | |
| Comparing versions of a pull request after a force push | Component `pulls` | done | GitHub can't |
| Commit comments | Core | done | |
| Discussions | Component `discussions` | done | |
| Projects: tables, boards, fields | Component `projects` | done | |
| Wikis | Component `wiki` | done | A git repository, as on GitHub |
| Snippets (gists) | Component `snippets` | done | API keeps the `/gists` paths |
| Stars, follows, activity feed | Component `social` | done | |
| Watching and notifications | Core | done | Inbox always, mail when a mail server is set. Failed workflow runs too |
| Search: repositories, issues, code, commits, users | Core | partial | There is no index for code: a search that names no owner or repository looks through the 100 that were pushed to last |
| Mentions, references, closing keywords | Core | done | |
| Saved replies, blocking, interaction limits | Core | done | |
| Noodles (shared planning workspace) | Left out | | Preview product built around Copilot |
| Sponsors | Left out | | Handling money doesn't belong in a git host |
| Marketplace, classroom, education, campaigns | Left out | | Commercial or programme-specific |

## Accounts and access

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Password login, two-factor codes, recovery codes | Core | done | Weak and leaked passwords are refused |
| Passkeys | Core | done | Tried with a virtual device in Chromium |
| Asking again before keys, tokens and other ways in are added | Core | done | Like sudo mode |
| Login with an outside provider (OpenID Connect) | Component `oidc_login` | done | Tried with a stand-in for a provider |
| Open registration, invitations, approval | Core | done | Setting: open, approval, closed |
| Organisations, teams, nested teams, five repository roles | Component `orgs` | done | |
| Personal tokens with scopes, tokens limited to repositories | Core | done | |
| OAuth apps, device flow | Component `apps` | done | Needed for `gh auth login` in a browser |
| Installable apps with short-lived tokens | Component `apps` | done | |
| Confirming an email address before making things | `verify_email` | done | Off by default. Holds back what GitHub holds back. See [Confirmed addresses](setup.md#confirmed-addresses) |
| Deleting an account, one's own or as an administrator | Core | done | On the web, over the API and on the command line. Unlike at GitHub, only the last owner of an organization has to hand it over first |
| Audit log | Core | done | |
| SAML, SCIM, managed users | Left out for now | | OpenID Connect covers self-hosted needs |
| Enterprises above organisations | Left out | | The instance is the enterprise |
| Plans, billing, usage charges | Left out | | Nothing is sold here |

## Automation

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| REST API | Core | partial | See "Coverage" below |
| GraphQL API | Component `graphql` | partial | What `gh` asks for and the common parts of the rest: the schema has what works, and nothing else |
| Webhooks, delivery log, redelivery | Component `webhooks` | done | |
| Commit statuses, check suites and runs | Core | done | |
| CI: workflows, runs, logs, artifacts, caches, secrets | Component `ci` | done | Reads existing workflow files |
| Matrix, reusable workflows, composite, script and container actions | Component `ci` | done | |
| Background and parallel steps | Component `ci` | done | |
| Runners: own machine, container, E2B, Vercel, Modal, Daytona | Component `ci` | done | E2B, Vercel, Modal and Daytona were only tried against stand-ins, never with a real account |
| Environments and deployments | Component `ci` | done | |
| Signed identity tokens for cloud login (OIDC) | Component `ci` | done | |
| Artifact attestations | Left out for now | | Depends on a public transparency log |
| Hosted runner fleets, runner images | Left out | | |

## Publishing

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Releases, assets, generated notes, immutable releases | Component `releases` | done | |
| Packages: containers, npm, Maven, NuGet, RubyGems | Component `packages` | done | Each format has its own switch. NuGet was tested without the real client |
| Packages: PyPI, Cargo, Go, generic files | Component `packages` | done | GitHub doesn't have these |
| Pages with custom domains | Component `pages` | partial | No Jekyll themes, no certificates by itself |

## Security

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Secret scanning and push protection | Component `secret_scanning` | done | |
| Dependency graph and SBOM export | Component `dependencies` | done | |
| Vulnerable dependency alerts | Component `dependencies` | done | Uses the public OSV database. Tried with a copy of its answers |
| Automatic update pull requests | Left out for now | | Renovate works against the API |
| Code scanning alerts from SARIF uploads | Component `code_scanning` | done | Bring your own analyser |
| Built-in code analysis | Left out | | CodeQL's licence doesn't allow it |
| Security advisories, private reports | Component `advisories` | done | |

## Beyond GitHub

| Feature | Place | State | Notes |
| --- | --- | --- | --- |
| Federation between instances | Component `federation` | done | Between instances of this program. Not tried with Forgejo or Mastodon |
| Import from GitHub | Component `import` | done | Code, issues, pull requests, reviews, releases, labels, milestones, wiki, discussions, rulesets. Not packages, projects and old runs |
| Instance name, logo and colours | Core | done | |
| One program, SQLite or PostgreSQL | Core | done | |
| `merg` command line | Core | partial | Same commands and flags as `gh`, without codespace, copilot, agent-task, attestation, preview and searching for extensions |

## Coverage of the REST API

GitHub's description of 2026-03-10 has 1307 operations. 272 of them belong to
products that are left out: agents and Copilot, codespaces, billing, classroom,
hosted machines, campaigns and the like. Of the other 1035, this server answers
**769**. A test compares the answers with that description, in both hash
formats, apart from those for CI, packages, sites and scanning, which have tests of
their own.

Complete: activity, codes-of-conduct, dependency-graph, emojis, gists, git, gitignore, licenses, markdown, projects, rate-limit, reactions, search, teams.

| Group | Answered | Missing |
| --- | --- | --- |
| actions | 108 of 200 | Machines and images that GitHub hosts, groups of runners, settings for a whole organization, policies |
| apps | 28 of 37 | The marketplace |
| checks | 11 of 12 | Which apps get suites by themselves |
| code-scanning | 12 of 26 | CodeQL databases, fixes by AI |
| dependabot | 18 of 30 | Pull requests that update packages |
| interactions | 9 of 16 | Limits on how many pull requests somebody opens |
| issues | 58 of 66 | Artifacts and suggestions of agents |
| meta | 4 of 5 | A drawing of a mascot |
| orgs | 58 of 116 | Attestations and records of artifacts, statistics of API use, roles of one's own, a say over the personal tokens of members |
| packages | 24 of 27 | Conflicts from an old registry |
| pulls | 34 of 41 | Artifacts and reviews of agents |
| repos | 189 of 204 | Attestations, versions of rulesets and a log of what they stopped, checks by apps before a deployment |
| secret-scanning | 6 of 23 | Patterns of one's own, settings for a whole organization |
| security-advisories | 6 of 14 | One advisory of the worldwide list, comments, asking for a CVE |
| users | 42 of 55 | Attestations, issue types and fields of a person |

`FORGE_OPENAPI=file FORGE_MISSING=1 go test ./internal/server -run Coverage -v`
lists every missing one. There are also operations that GitHub doesn't have, for
imports, converting a repository, sites, runners and agents.

## AI, off unless you ask for it

There is no assistant here, and none of the pages push one. There is one switch,
`[ai] enabled`, which is off by default and turns off everything in this section
at once. With it off, nothing in the interface mentions AI. The server has no
agent of its own: it starts the command line of an existing coding agent.
[ai.md](ai.md) says how to set it up, where the code goes, and what text from
strangers can't make it do.

| Part | How it works here | State |
| --- | --- | --- |
| Reviewer for pull requests | A repository turns it on and picks an agent. It leaves comments, never an approval | done |
| Help with sorting issues | The same agent suggests labels and likely duplicates when someone asks | done |
| Why a job failed | The same agent reads the log when someone asks | done |
