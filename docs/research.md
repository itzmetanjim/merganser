# What GitHub is, and what its clients rely on

These are the notes the design rests on. They were taken in December 2026 from
primary sources: the source of GitHub's documentation (`github/docs`), its
published OpenAPI description (`github/rest-api-description`, API versions
`2022-11-28` and `2026-03-10`), its public GraphQL schema, the source of the
`gh` command line (`cli/cli`), and the OpenSSH source and release notes.
Everything here is in our own words.

## Size of the thing

- 1,307 REST operations on 858 paths. The largest groups are repositories
  (204), CI (200), organisations (116), issues (66), users (55), codespaces
  (48), Copilot (47) and pull requests (41).
- About 150 operations belong to products we leave out on purpose (Copilot,
  agents, codespaces, billing, classroom, hosted compute, marketplace).
- GraphQL covers much of the same ground. `gh` needs it: pull requests, issues,
  projects, discussions and repository lists go through GraphQL, while CI,
  releases, keys, secrets and rulesets mostly go through REST.

## Things that changed recently and are easy to get wrong

| Subject | State in December 2026 |
| --- | --- |
| SHA-256 repositories | Public preview on github.com since 3 December 2026. Chosen at creation, never changed later, no conversion. New `hash_algorithm` field on repository creation and a `GET /repos/{owner}/{repo}/hash-algorithm` endpoint. Not planned for GitHub Enterprise Server yet. |
| Stacked pull requests | Built in. A `stack` object on pull requests, a `/stacks` REST API, atomic merges of a whole stack, rules evaluated against the base of the stack. |
| REST API version | `2026-03-10` drops several long-deprecated fields (`rate`, `permission` on team creation, `use_squash_pr_title_as_default`, `assignee`, ...). Clients pick a version with a header, and most still send `2022-11-28`. |
| Asynchronous merge | `PUT .../merge-async` plus polling. Required there for stacks. |
| Issue fields, issue types, relations | Typed fields, types, sub-issues, blocked-by and relates-to links are all REST resources. |
| Workflow syntax | Steps can run in the background (`background`, `wait`, `wait-all`, `cancel`, `parallel`), schedules take a `timezone`, workflows take a `cache-mode`, YAML anchors work, and there is a `case()` function. |
| Post-quantum SSH keys | Not mentioned anywhere in GitHub's documentation. See below. |

## SSH key types

`mldsa44-ed25519` is the name `ssh-keygen -t` takes. On the wire the key and
signature algorithm is **`ssh-mldsa44-ed25519`** (certificates:
`ssh-mldsa44-ed25519-cert`). It is a composite of ML-DSA-44 and Ed25519, from
`draft-ietf-sshm-composite-sigs-01`.

**Keys have to come from OpenSSH 10.6 or newer.** OpenSSH 10.4 and 10.5 had an
experimental version under another name, `ssh-mldsa44-ed25519@openssh.com`. The
name is part of the key, so those keys must be made again. Adding one here gives
an error that says so. The current OpenSSH source also has `ssh-mldsa87-p384`.

`golang.org/x/crypto/ssh` 0.62 with Go 1.27 implements the same draft, plus the
plain `ssh-mldsa-44`, `-65` and `-87` types, for keys, host keys and
certificates. That settled the choice of SSH library: no fork is needed. It
does not implement `ssh-mldsa87-p384` or WebAuthn security-key signatures.

GitLab has accepted these keys since 19.7 (December 2026). GitHub added a
post-quantum key exchange in September 2026, requires new RSA keys to have at
least 3,072 bits, and says it will stop taking SHA-1 `ssh-rsa` signatures on
13 January 2027. It has announced nothing for post-quantum user keys.

## What existing clients depend on

**`gh` with a self-hosted server**

- Any host that isn't github.com is treated as an enterprise server: REST at
  `https://HOST/api/v3/`, GraphQL at `https://HOST/api/graphql`, snippets at
  `https://HOST/gist/`. It insists on HTTPS and refuses a port in the host
  name.
- It asks `/meta` for `installed_version` and turns features on from that
  number, and uses GraphQL introspection (`__type`) for others: merge queue,
  blocked-by links, `visibility`, `autoMergeAllowed`, pull request templates,
  the `ISSUE_ADVANCED` search type.
- Browser login uses the OAuth device flow (`/login/device/code`,
  `/login/oauth/access_token`) with a client ID that is compiled in. An
  enterprise server has that client registered from the start.
- Token login reads `X-OAuth-Scopes` and wants `repo` and `read:org`. A missing
  header is accepted.
- As a git credential helper it hands git the user name and the token as a
  password over HTTP Basic.

**Octokit and other REST clients**

- `Link` headers with `rel="next"`, `prev`, `first`, `last`. Clients follow
  them and don't build page URLs. Default page 30, maximum 100, larger values
  are lowered without an error.
- `X-RateLimit-Limit`, `-Remaining`, `-Used`, `-Reset`, `-Resource`, and
  `Retry-After` on secondary limits.
- Errors are JSON with `message`, `documentation_url`, `status`, and for a
  422 an `errors` list of `{resource, field, code}`.
- A private thing you can't see is a 404, not a 403. A wrong method is a 404
  too.
- `ETag` with `If-None-Match`, and a 304 that costs nothing.
- Media types: `application/vnd.github.raw`, `.html`, `.diff`, `.patch`,
  `.sha`, `.text`, `.full`, `.star`, `.object`.
- `upload_url` on a release is a URI template on another base path.

**Webhook receivers**

- The event name, delivery ID and HMAC signature are read from
  `X-GitHub-Event`, `X-GitHub-Delivery` and `X-Hub-Signature-256`. Receivers
  can't be migrated without those exact names.

**CI**

- Workflow files are looked for in `.github/workflows`. Third-party actions
  read `GITHUB_*` and `RUNNER_*` variables and the `github` expression context,
  and write to the files that `GITHUB_OUTPUT`, `GITHUB_ENV`, `GITHUB_PATH`,
  `GITHUB_STEP_SUMMARY` and `GITHUB_STATE` name.
- The official artifact library refuses to run its current version against any
  server that isn't github.com, so upload and download need built-in
  implementations here.

**git**

- `https://HOST/OWNER/REPO.git` and `git@HOST:OWNER/REPO.git`. Pull requests
  are readable as `refs/pull/N/head` and `refs/pull/N/merge`.
- Fork-aware tools read `/OWNER.keys` and `/OWNER.gpg`, `.diff` and `.patch`
  suffixes on pull requests and commits, `/archive/refs/...` and
  `/releases/download/...`.

## Where GitHub falls short, and what we do about it

| Gap | Here |
| --- | --- |
| Hash algorithm is fixed for life, SHA-256 is a preview | Both formats from the first release, and a repository can be converted, with old IDs still resolving |
| No post-quantum SSH user keys (GitLab has them) | Accepts `ssh-mldsa44-ed25519` and plain ML-DSA keys, for login, deploy keys and commit signatures, and offers a post-quantum host key |
| Installations are islands | Optional federation over ActivityPub with the ForgeFed vocabulary |
| Package formats stop at container, npm, Maven, NuGet and RubyGems | Adds generic files, PyPI, Cargo and Go modules |
| Reviews get lost after a force push | Compares versions of a pull request with `git range-diff` |
| Two APIs that cover different halves | Both APIs run on the same code, and gaps in one are not a reason to leave the other out |
| CI can only be tried by pushing | `merg run local` runs a workflow on your machine with the same runner code |
| Logs and artifacts expire on the host's terms | Retention is an instance setting |
| Stacks need the web page, an extension, or a special endpoint to merge | The ordinary merge endpoint handles a stack |

## Other hosts and federation

- Gitea (MIT), Forgejo (GPL-3.0 or later) and GitLab CE (MIT) all store SHA-256
  repositories. Gitea and Forgejo run workflow files that look like GitHub's
  with their own runner. None of their code is used here.
- ForgeFed extends ActivityPub with repositories, tickets, patches and pushes.
  Forgejo has shipped federated stars and is still working on user activity and
  signatures. No two unrelated forges open pull requests on each other today,
  so the goal here is modest: instances of this software talk to each other,
  using the public vocabulary where one exists.
- HTTP message signatures come in two kinds: the old Cavage draft that Mastodon
  and most of the network use, and RFC 9421.
