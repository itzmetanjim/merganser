# Merganser

A git host that you run yourself. People and tools that know GitHub find their
way around at once: the same tabs in the same places, the same REST and GraphQL
APIs, the same workflow files, and `gh`, Octokit and coding agents work against
it when you give them its address.

- **Everything in one program.** `merganser` is the server, the CI runner and the
  admin commands. It needs `git`, and nothing else. The data goes to SQLite, or to
  PostgreSQL when you outgrow that.
- **SHA-1 and SHA-256.** Each repository has one or the other, and everything
  works the same in both: pull requests, signatures, large files, CI, the API.
- **New keys.** SSH with ML-DSA-44 + Ed25519 for signing in, for the server's own
  key and for signed commits, next to the kinds that everybody has.
- **Parts that you can leave out.** CI, sites, packages, wikis, projects and some
  twenty others each have a switch. A part that is off is gone: no tab, no API,
  no background work.
- **Yours or somebody else's machines.** CI jobs run on this server, in
  containers, on your own runners, or in a sandbox at E2B, Vercel, Modal or
  Daytona.
- **Federation, if you want it.** Follow, star, report issues and send pull
  requests to repositories on other instances. Off by default.
- **A way in.** Bring a repository over from GitHub with its issues, pull
  requests, reviews, releases and history, under the same numbers.
- **`merg`** does on the command line what `gh` does, with the same commands.

The name is only a default. `instance.name` in the configuration changes it on
all pages, mails and in the API.

## Try it

You need Go 1.27 or newer and git 2.40 or newer.

```sh
git clone https://github.com/itzmetanjim/merganser
cd merganser
go build -o bin/ ./cmd/...
bin/merganser demo
```

Open <http://localhost:3000> and sign in as `mira` with the password
`low water at dawn`. The demo has made-up people and projects, answers only to
your own machine, and is thrown away when you stop it. `--data directory` keeps it.

To use git or `merg` with the demo, sign in from the command line too:

```sh
bin/merg auth login --hostname http://localhost:3000
bin/merg repo clone harbor/tidepool
```

## Run it

```sh
bin/merganser config init merganser.toml
bin/merganser serve
```

The first account that is made runs the instance. [Setup](docs/setup.md) has the
rest: a real address with TLS, mail, PostgreSQL, containers and backups.

## Read on

| | |
| --- | --- |
| [Setup](docs/setup.md) | Running an instance for real |
| [Coming from GitHub](docs/coming-from-github.md) | Bringing repositories over, `gh`, Octokit, agents, and what is different |
| [CI](docs/ci.md) | Workflows, and where jobs run |
| [Packages and sites](docs/packages-and-sites.md) | npm, containers and the others; websites from a repository |
| [Federation](docs/federation.md) | Working with other instances |
| [AI reviewer](docs/ai.md) | Off by default. How to let an existing coding agent review pull requests |
| [Feature map](docs/feature-map.md) | What GitHub has, and what became of it here |
| [Architecture](docs/architecture.md) | How it is built, and why |

## Working on it

```sh
go test ./...
FORGE_TEST_POSTGRES="postgres://…" go test ./...            # the same on PostgreSQL
FORGE_TEST_DOCKER_IMAGE=some/image go test ./internal/...   # with the tests that need containers
FORGE_TEST_BROWSER=/path/to/chrome go test ./internal/server # with the tests in a browser
```

The tests in a browser run by themselves where Chromium or Chrome is installed.

The pages need no build step. `scripts/vendor.sh` fetches the fonts, icons and two
scripts that are kept in the repository. Whose work is in here is listed in
[THIRD_PARTY.md](THIRD_PARTY.md).

Merganser isn't made by GitHub and has nothing to do with it. GitHub is a
trademark of its owner, and is named here only to say what this works with.
