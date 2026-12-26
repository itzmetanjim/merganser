# Packages and sites

## Packages

Packages belong to a person or an organization, and can be tied to a repository.
Each format has its own switch under `[packages]`. The page of a package shows the
exact commands for it. These are the addresses, for a server at
`https://code.example.org` and the owner `harbor`:

| Format | Address |
| --- | --- |
| Containers | `code.example.org/harbor/NAME:TAG` |
| npm | `https://code.example.org/_registry/npm/`, for the scope `@harbor` |
| Maven, Gradle | `https://code.example.org/_registry/maven/harbor/REPOSITORY` |
| NuGet | `https://code.example.org/_registry/nuget/harbor/index.json` |
| RubyGems | `https://code.example.org/_registry/rubygems/harbor` |
| PyPI | `https://code.example.org/_registry/pypi/harbor/` to upload, with `simple/` to install |
| Cargo | `sparse+https://code.example.org/_registry/cargo/harbor/` |
| Go | `GOPROXY=https://code.example.org/_registry/go` |
| Any file | `https://code.example.org/_registry/generic/harbor/NAME/VERSION/FILE` |

The password is a token with the scope `write:packages`, or `read:packages` to
fetch only. In a workflow the job's own token works, with `packages: write` in
`permissions`.

`docker` only talks to servers with TLS, or to `localhost`.

These were tried with the real `npm`, `docker`, `mvn`, `pip`, `twine`, `cargo`,
`gem`, `bundle` and `go`. NuGet was only tested with requests like the ones that
`dotnet` makes.

## Sites

A repository can publish a website, from a branch or from a workflow. Sites run
scripts that other people wrote, so they never share an address with the pages
of the server. Choose one:

```toml
[pages]
domain = "sites.example.org"   # HARBOR.sites.example.org/REPOSITORY
```

This needs a DNS entry for `*.sites.example.org` and a certificate for it, and
the proxy has to pass these names on to the same port. Take a domain that isn't
below the one of the server.

```toml
[pages]
listen = ":3001"               # https://code.example.org:3001/harbor/REPOSITORY
url = "https://code.example.org:3001"
```

This is easier, but all sites share one address.

Without either there are no sites. A repository can also have a domain of its
own. It only has to point to the server: the first repository that names a
domain gets it, and nobody checks who owns it. The server doesn't get
certificates by itself, so the proxy has to.

Markdown in a branch becomes plain pages. Jekyll themes and Liquid tags aren't
run: build those in a workflow and publish the result with the usual steps.
