# CI

Workflows are the files that you know from GitHub, unchanged: triggers, jobs,
matrices, services, containers, reusable workflows, composite, script and
container actions, artifacts, caches, environments, concurrency, summaries and
identity tokens. They live in `.forge/workflows/`, or in `.github/workflows/`
when there is no such directory.

The variables of a job keep the names that existing steps read, such as
`GITHUB_REF`. The same values are there under `FORGE_`.

## Where jobs run

A job goes to a registered runner that has all its labels and is there. If none
is, it goes to what `[ci] runner` names:

| `runner` | What happens |
| --- | --- |
| `none` | The job waits for a runner. This is the default |
| `host` | It runs straight on the server. **Everybody who can push can then run commands as the user of the server, which can read all repositories and the database.** Only for a server of your own |
| `docker` | One container for each job, with the image of `[ci] image`, on the server |
| `e2b` | A sandbox at e2b.dev, or at your own E2B server. Needs `e2b_api_key` |
| `vercel` | A sandbox at Vercel. Needs `vercel_token`, `vercel_team` and `vercel_project` |
| `modal` | A sandbox at Modal. Needs `modal_token_id` and `modal_token_secret` |
| `daytona` | A sandbox at Daytona. Needs `daytona_api_key` |
| `command` | Your own program, started with `RUNNER_URL` and `RUNNER_TOKEN` set. It has to start `merganser runner --once` somewhere |

`[ci] labels` says which `runs-on` this place serves, and `capacity` how many jobs
run at once. `ubuntu-24.04` and the like count as `ubuntu-latest`.

A sandbox downloads the runner from the server, so it has to reach the server's
public address, or `[ci] url` if that is another one. It needs `git` and `curl` or
`wget` in its image, and `node` for steps written in JavaScript.

More settings for two of the services, all under `[ci]`:

| Setting | What it does |
| --- | --- |
| `modal_app` | The app at Modal that the sandboxes belong to, `merganser-ci` by default. It is made when it isn't there |
| `modal_image` | An image from a registry. Empty takes the one of `[ci] image` |
| `modal_environment` | The environment at Modal. Empty takes the one that Modal takes by default |
| `daytona_image` | The name of an image that you registered at Daytona, not an address in a registry. Empty takes Daytona's own, whose list of tools doesn't name `git`, so jobs that check out code most likely need one of yours |
| `daytona_region` | A region, like `eu` or `eu-central-fra-1`. Empty takes the default one of the account |
| `daytona_url` | Another address of the API |

A sandbox at Modal or Daytona is there for one job, and for 24 hours at most, even
if `job_minutes` allows more. No amount of processors or memory is asked for, so
each service gives what it gives by default.

## Your own runners

The settings of a repository, an organization and the instance have a page for
runners. It shows the command with a token that works for an hour:

```sh
merganser runner --url https://code.example.org --token …
```

`--image` runs each job in a container. Without it jobs have the rights of whoever
starts the runner, so use a machine that holds nothing else.

## What containers can and can't do

- A job's container gets no socket of the container engine, so `docker build`
  inside of a job doesn't work by itself. Use a runner of your own without
  `--image` for that, or a builder that needs no engine.
- Options in a workflow that would reach the machine around the container, like
  `--privileged` or mounts of its directories, are refused.
- A service with `ports: ["5432:5432"]` answers at `localhost:5432`, and always
  under its own name. A port that leads to another number, like `5433:5432`,
  works only through the name, as `db:5432`, and the log says so. No port is
  opened on the server.

## Steps with `uses`

`uses: owner/name@v1` is looked up on this server first, then at `actions_url`,
which is github.com by default. The steps for checkout, artifacts, caches and
sites are built into the runner, since the originals talk to services that only
exist at GitHub. Everything else is fetched and run as it is.

## Who hears about a run

A run that fails goes to the inbox of whoever started it, and to their mail when
a mail server is set. A run on a schedule goes to whoever changed the `schedule`
last, or switched the workflow on again after that. Under Settings, Notifications,
everybody chooses whether they want the inbox, the mail, both or neither, and
whether runs that go well count too. Whoever ignores a repository hears nothing.

## Secrets and changes from outside

- Secrets and variables belong to a repository, an environment or an
  organization. They are sealed in the database and cut out of logs.
- A pull request from a fork gets no secrets and a token that can only read.
  Somebody who can write has to let it run first, for people who are new here,
  for people without a merged change, or for everybody from outside. That is a
  setting of the repository.
- Repositories that were imported have CI switched off until you turn it on.

## On your own computer

```sh
merg run local            # the workflows for a push
merg run local test.yml --job unit
```

## Not there

Runners for macOS and Windows exist only as far as you register one there, and
nobody has tried that. There are no larger hosted machines, and no artifact
attestations. The four sandbox services, E2B, Vercel, Modal and Daytona, were
tested against stand-ins, and none of them with a real account.
