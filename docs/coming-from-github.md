# Coming from GitHub

## Bring a repository over

On the web: the plus sign at the top, then "Import a repository". Or:

```sh
export MERG_IMPORT_TOKEN=…     # a token from GitHub
merg repo import https://github.com/you/thing
```

The token needs to read the repository. For private ones that is the scope
`repo`, or a fine-grained token with read access to contents, issues, pull
requests, metadata and discussions. Public repositories also work without a
token, but slowly, because GitHub allows few requests then, and without their
discussions.

| Comes over | |
| --- | --- |
| Code | All branches, tags and pull request heads, large files, the wiki |
| Issues and pull requests | Under the same numbers, with dates, authors, comments, reviews, conversations on lines, reactions, history and links between them |
| Around them | Labels, milestones, releases with files, discussions, attachments |
| Settings | Description, topics, branch protection and rulesets, variables, the names of secrets |

| Doesn't | Because |
| --- | --- |
| Values of secrets | GitHub never gives them out. The page of the import lists which ones to enter |
| Runs of workflows and their logs, packages, projects | Not done yet |
| Stars, watchers, forks | They belong to accounts over there |
| Webhooks and deploy keys | They hold secrets, and something else would act twice |

People are kept as stand-ins like `ada@github.com`. An administrator can hand
what a stand-in wrote to an account here, under Administration, People from
imports.

The import can be run again to fetch what is new, until you switch. Workflows
stay off in the copy, so that nothing is deployed twice. Turn them on in the
settings.

You can have the copy in SHA-256. The history gets new IDs then, old IDs in
texts and addresses still lead to the right commit, and signatures of old commits
can't be checked any more, since they sign the old IDs.

## Point git to it

```sh
git remote set-url origin https://code.example.org/you/thing
git push                       # the password is a token, not that of your account
```

or with SSH, after adding your key: `ssh://git@code.example.org:2222/you/thing`.

SSH keys with ML-DSA-44 + Ed25519 need OpenSSH 10.6 or newer on your side:
`ssh-keygen -t mldsa44-ed25519`.

## Keep using `gh`

`gh` talks to other servers with `GH_HOST`, as long as they have TLS:

```sh
gh auth login --hostname code.example.org
export GH_HOST=code.example.org
gh pr create
```

`gh` finds the server by itself in a clone whose remote points to it.

`merg` has the same commands and flags with the names of this place, and also
takes servers without TLS. `gh gist` is `merg snippet`, and `gh codespace`,
`gh copilot`, `gh agent-task` and `gh attestation` have no counterpart.

```sh
merg auth login --hostname code.example.org
```

## Scripts, libraries and agents

| What | Address |
| --- | --- |
| REST | `https://code.example.org/api/v3` |
| GraphQL | `https://code.example.org/api/graphql` |
| Uploads | `https://code.example.org/api/uploads` |

This is where programs look on a self-hosted GitHub. Most need one setting:

```js
new Octokit({ baseUrl: "https://code.example.org/api/v3", auth: token })
```

```sh
export GITHUB_API_URL=https://code.example.org/api/v3   # what many scripts read
```

A coding agent that uses `gh` needs `GH_HOST` and a login, or `GH_ENTERPRISE_TOKEN`.
One that uses a library needs the base address. Webhooks are sent under the header names that receivers expect,
with the same payloads and signatures.

Tokens look different: they start with `mgp_`, `mgf_`, `mgo_`, `mgu_`, `mgi_`,
`mgj_` or `mgr_`. Programs that check for `ghp_` complain.

## What is different

- **Object IDs can have 64 characters.** Repositories say which kind they have in
  `hash_algorithm`. Scripts that look for exactly 40 characters miss the longer
  ones.
- **A push with credentials in it is let in with an option.** It is stopped at
  first, as you know it. If they are harmless, `git push -o allow-secret` takes
  the place of the link that GitHub gives you. The credentials are then listed
  under Security, with the name of whoever let them in, and the administrators
  of the repository hear of it. With a reason, as in
  `-o allow-secret=used_in_tests` or `=false_positive`, the alert is closed at
  once, and `=will_fix_later` leaves it open. The editor and the upload page ask
  for the reason, and the API answers with a `placeholder_id` for each, as you
  know it.
- **CI is called Workflows** on the pages, and gists are snippets. The addresses
  and the API keep the old names.
- `.forge/` is read before `.github/` for workflows, templates and code owners.
- Code search has no index. Name a repository or an owner, or it only looks
  through the 100 repositories that were pushed to last.
- There is no web IDE, no hosted development machine, no marketplace, and the
  server doesn't analyse code by itself. Results of other tools can be uploaded.
- There is no assistant. A repository can let an existing agent review pull
  requests, if the server allows it. See [AI reviewer](ai.md).

[The feature map](feature-map.md) lists the rest.
