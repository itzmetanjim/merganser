# The AI reviewer

It is off, and nothing in the interface mentions AI until you turn it on.

There is no agent in here. The server starts the command line of a coding agent
that already exists, gives it a copy of the code to read, and posts its answer
as a comment. A repository can use it for three things, each with its own
switch:

- **Reviews of pull requests:** when somebody who can write asks, for each new
  pull request, or again after each push. The agent stands in the list of
  people who can be asked for a review.
- **Sorting an issue:** labels that may fit and issues about the same thing.
  Only the people who can write see the answer, until they use it.
- **Why a job failed:** a button above the log of a failed job.

## Turning it on

1. Make a container image that has the agent in it. Nothing else is needed in
   the image. For Claude Code this is enough:

   ```dockerfile
   FROM node:22-slim
   RUN npm install -g @anthropic-ai/claude-code
   ```

   ```sh
   docker build -t local/claude-code .
   ```

2. Add this to the configuration and restart the server:

   ```toml
   [ai]
   enabled = true

   [[ai.agents]]
   id = "claude"
   name = "Claude Code"
   uses = "claude"
   image = "local/claude-code"
   env = { ANTHROPIC_API_KEY = "…" }
   sends_to = "Anthropic, over its API"
   ```

3. In a repository, open Settings, AI agent, and choose it.

`uses` knows how to start `claude`, `codex`, `gemini` and `opencode` so that they only
read and answer. For any other agent, give a `command`. It gets the task on its
standard input, or in place of `{task}`, and prints its answer. `args` adds
arguments, for example `["--model", "…"]`.

| Setting of an agent | Meaning |
| --- | --- |
| `id` | Short name. The agent writes as `ai-ID[bot]` |
| `name` | What people see |
| `uses` or `command` | How to start it |
| `args` | More arguments |
| `image` | Container image to start it in |
| `on_server` | Start it on the server itself instead. Read the warning below |
| `network` | Container network to use |
| `env` | The only variables that it gets |
| `sends_to` | Who gets to see the code. Shown wherever somebody can choose or ask the agent |

A file `.forge/review.md` on the main branch tells the agent what matters in a
repository. The copy in a pull request is ignored.

## Turning it off

- `ai.enabled = false` in the configuration turns all of it off for good.
- "Turn off all AI features" under Administration, AI agents does the same at once,
  also to what is running, without a restart.
- Each repository has its own switch, which starts as off.

## Where the code goes

To whoever the agent talks to. With a hosted model that is a company, and with
a model of your own it can be your own machine. The server can't check this, so
`sends_to` has to be filled in, and people see it before they choose or ask.

For a review the agent gets the files of the repository, the change, the
description, the commits and the conversation. For an issue it gets the issue,
the names of the labels and the titles of the other issues. For a failed job it
gets the end of the log, the workflow file, the change and the files.

## What a pull request can't make it do

The text of a pull request comes from strangers, and it may try to talk to the
agent. The prompt says to ignore that, but prompts are no protection, so this
holds even when the agent does what the stranger wants:

- It has no token for this server and no access to its files, and it gets none
  of the repository's secrets. All it holds is the key of its own model.
- It runs as an ordinary user without any rights, in a container that is thrown
  away. The files it reads belong to somebody else there.
- It can't approve, merge, push or label. Whatever it answers becomes a review
  of the kind "comment".
- Files that agents take instructions from, like `CLAUDE.md`, `AGENTS.md` or
  `.cursor/`, are left out of the copy. Changes to them are still in the diff.
- Its answer is shown without pictures and without links to other sites, since
  a picture could carry what it has read to somebody else's server as soon as
  a person opens the page. It can't notify anybody by writing `@name`.
- The values in `env` are cut out of what it says.
- Pull requests of people who can't write are only reviewed when somebody asks,
  unless the repository says otherwise.

One thing is left to you. An agent that can run commands or open web pages could
send what it reads, and the key of its model, to another address. `claude` is
started without such tools. The others have more, and `codex` runs with its own
sandbox off, because that doesn't work inside of a container without rights. To
close this, set `network` to a container network that only leads to the model:

```sh
docker network create --internal agents
# A proxy that sits on both networks and lets only the model's host through:
docker run -d --name agents-proxy --network agents …
docker network connect bridge agents-proxy
```

```toml
network = "agents"
env = { HTTPS_PROXY = "http://agents-proxy:3128", CODEX_API_KEY = "…" }
```

**On the server itself:** with `on_server = true` there is no container. The
agent then runs as the user that the server runs as, and can read all that the
server can, which is every repository and the database. Only do this with an
agent that has no commands and no web access, or on a machine where everybody
may see everything.

## Limits

| Setting of `[ai]` | Default | Meaning |
| --- | --- | --- |
| `minutes` | 20 | How long an agent may take |
| `at_once` | 2 | How many run at the same time on this server |
| `runs_per_day` | 50 | For each repository. 0 is no limit |
| `diff_kilobytes` | 600 | Bigger changes aren't sent |
| `code_megabytes` | 100 | Of bigger repositories only the changed files and as many others as fit are given |

## Over the API

Asking for a review is the same as asking a person, so
`merg pr edit 12 --add-reviewer 'ai-claude[bot]'` works, and so does `POST
/repos/{owner}/{repo}/pulls/{number}/requested_reviewers`. For the rest:

| Request | What it does |
| --- | --- |
| `GET`, `PUT /repos/{owner}/{repo}/agent` | What the repository uses: `agent`, `reviews` (`asked`, `opened`, `pushed` or empty), `strangers`, `issues`, `jobs` |
| `POST /repos/{owner}/{repo}/agent-runs` | Ask about an `issue_number` or a `job_id` |
| `GET /repos/{owner}/{repo}/agent-runs` | What was asked, with `number` for one issue or pull request |
| `GET`, `DELETE /repos/{owner}/{repo}/agent-runs/{id}` | See one, or stop it |

## What was tried

Claude Code 2.1.358 and Codex 0.180.0 were run in containers by this server, and
Gemini CLI 0.74.1 and OpenCode 1.19.6 with the same command lines outside of it.
All of them talked to a stand-in for the model that always gives the same
answer. The images held only the agent, copied in, because the recipe above needs a
registry that the test machine couldn't reach. No review by a real model was part of the tests, so how good the reviews
are depends on the agent and isn't known from here.
