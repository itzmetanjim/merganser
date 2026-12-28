# Setting up an instance

## What you need

- A machine with Linux or macOS. Windows builds, but nobody has tried it.
- `git` 2.40 or newer. Newer is better: the tests ran with the version named at
  the end of this page.
- Go 1.27 to build the two programs. They don't need it afterwards.

```sh
go build -ldflags "-X github.com/itzmetanjim/merganser/internal/brand.Version=$(git describe --always --dirty)" -o /usr/local/bin/ ./cmd/...
```

The build stamps the version with the commit, so `merganser --version` says
what is running.

## First start

```sh
merganser config init /etc/merganser/merganser.toml
```

This writes all settings with their defaults and a comment on each. These are the
ones to look at first:

```toml
[instance]
name = "Harbor Code"
url = "https://code.example.org"
data = "/var/lib/merganser"

[accounts]
registration = "invite"        # open, approval, invite or closed
```

`url` has to be what people type, because clients, mails and cookies depend on
it. It can't have a path: programs that talk to a self-hosted GitHub expect the
server at the root.

Make your own account before others can reach the server, since **the first one
runs the instance**:

```sh
merganser user add ada --admin --email ada@example.org
merganser serve
```

The configuration is looked for in `--config`, `FORGE_CONFIG`,
`./merganser.toml` and `/etc/merganser/merganser.toml`, in that order. Each
setting can also come from the environment: `FORGE_INSTANCE__NAME` is `name` in
`[instance]`. `merganser config check` says what the server would use.

## As a service

```ini
# /etc/systemd/system/merganser.service
[Unit]
Description=Merganser
After=network-online.target

[Service]
User=merganser
ExecStart=/usr/local/bin/merganser serve
Restart=on-failure
StateDirectory=merganser
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/merganser

[Install]
WantedBy=multi-user.target
```

The server sends its own SIGTERM on: stopping it waits up to 15 seconds for
requests to end.

## TLS

Either let the server do it:

```toml
[http]
listen = ":443"
tls_cert = "/etc/ssl/code.pem"
tls_key = "/etc/ssl/code.key"
```

or put a proxy in front, which is easier when it also gets the certificates.
With Caddy:

```
code.example.org {
    reverse_proxy 127.0.0.1:3000
}
```

```toml
[http]
listen = "127.0.0.1:3000"
trusted_proxies = ["127.0.0.1"]
```

With nginx, also set `client_max_body_size 0;` and `proxy_request_buffering off;`,
or big pushes and uploads fail, and pass on the host name with
`proxy_set_header Host $host;`.

`gh` only talks to servers with HTTPS and a certificate that the machine trusts.
`merg` also takes `http://` addresses.

With a certificate from an authority of your own, tell the server and each
runner where that authority is, or jobs can't check anything out:
`SSL_CERT_FILE=/etc/ssl/own.pem GIT_SSL_CAINFO=/etc/ssl/own.pem`. Steps that run
on the machine itself get both. Containers need an image that knows it.

## SSH

The server has its own SSH server on port 2222. It has nothing to do with the
one of the machine: no system user, no `authorized_keys`. To give people
addresses without a port, let it have port 22 and move the machine's own:

```toml
[ssh]
listen = ":22"
```

A program that isn't root needs `AmbientCapabilities=CAP_NET_BIND_SERVICE` in the
unit for that. The server makes three keys on the first start, one of them
ML-DSA-44 + Ed25519, and shows their fingerprints under `/about`.

## PostgreSQL

SQLite is fine for a team. For more, make an empty database and name it:

```toml
[database]
url = "postgres://merganser:secret@127.0.0.1/merganser"
```

You can move the records between the two at any time. Stop the server, then
ask it to copy the records into another, empty database:

```sh
merganser db copy "postgres://merganser:secret@127.0.0.1/merganser"
```

It names the target in the configuration, makes the schema there, copies every
table over and says what it did. Then point `[database] url` at the target,
start the server again, and keep a copy of the old database for a while. The
command works the other way too: `merganser db copy sqlite:/data/forge.db`
moves a PostgreSQL instance back to SQLite. The repositories, files and
`secret.key` in the data directory stay where they are: only the database
moves, and nothing changes on disk.

## Mail

Without `[mail] host` no mail goes out: notifications stay in the inbox on the
web, and lost passwords are set with `merganser user reset-link NAME`.

Each mail has a laid out part and a plain text with the same contents. The name,
the `accent` colour and the `logo` of `[instance]` appear in it: the colour when
it is written as `#rrggbb`, the logo when it is a PNG, JPEG or GIF file of up to
200 KB, because programs for mail show no SVG. Mails load nothing from anywhere
and don't tell whether they were read. Pictures in comments become links.

## Accounts and getting in

`[accounts]` says who can join and how. Some of it works by itself:

- **Passwords** need 8 characters. Common words with a few digits around them,
  the name of the account and simple patterns are refused. Each new password is
  also compared with the lists of leaked ones at
  [Pwned Passwords](https://haveibeenpwned.com/Passwords). The password never
  goes there, nor its hash: the server sends the first 5 of the 40 digits of the
  SHA-1, gets back all known hashes that start like that, and compares by itself.
  If the service doesn't answer within 4 seconds, the password is taken and the
  log says so. `leaked_passwords = ""` asks nobody, and an address of your own can
  stand there, if it speaks the same API. Passwords that people have now stay as
  they are.
- **What outlasts a session** asks for the password or a passkey again, when the
  last time was more than 15 minutes ago: new SSH and GPG keys, passkeys, tokens,
  email addresses, two-factor authentication and its recovery codes, authorizing apps,
  secrets of apps, and what administrators do with the rights and the sign-in of
  others. So a stolen or forgotten session can't be turned into a way in that
  stays. People who only sign in with an outside provider go there once more.
  Tokens and the API aren't asked.
- **Passkeys** need HTTPS, or `localhost`, and a name in `[instance] url` instead
  of an IP address. They belong to that name: after a move to another one,
  people add new ones. A passkey stands for the password and the second factor, so
  the device always asks for a finger, a face or a PIN.
- **Wrong guesses** are limited to 20 for each name and 100 from each address in
  15 minutes, and to 10 for codes and for confirming.
- **Links in mails** are stored as hashes, and mails that wait to be sent are
  encrypted with `secret.key`.

### Confirmed addresses

With a mail server, everybody who joins gets a mail with a link that confirms the
address. An address that isn't confirmed never counts for the commits of
somebody, for a new password or for an invitation. By default that is all.

```toml
[accounts]
verify_email = true
```

With this, new accounts have to confirm an address before they make things.
GitHub [holds the same things back](https://docs.github.com/en/account-and-profile/reference/email-addresses-reference).

| Until an address is confirmed | |
| --- | --- |
| Can't | make, fork or import repositories; open issues, pull requests and discussions; comment and review, on snippets as well; give stars; make or change projects and snippets; make access tokens; let programs and devices in or install apps; start workflows, by hand or by a push; join organizations; get mail about what happens |
| Can | sign in; look around; make an organization; change settings, SSH keys included; accept an invitation to a repository, pull from it and push to it; follow, watch and react |

It is the same on the web, in both APIs and with git. The answer is `403` with the
reason. What such an account commits on the web has its `noreply` address.

- **Nobody is locked out by turning it on.** It is for accounts made after the
  start that first had the setting. Older ones go on as before, and so do those
  that run the instance, and bots. Turning it off and on again draws the line
  anew. Without `[mail] host` it does nothing, and the log and Administration say
  so. When the mail server can't be reached at the start, the log says that too.
- **People** see a note on each page, can have the mail sent again and can use
  another address when they mistyped it: the first one that is confirmed becomes
  the main one. Five mails in 15 minutes are the limit.
- **A link** works for a day. Whoever is signed in to the account only opens it.
  Anywhere else it shows a button, because programs that look through mail open
  links too.
- **No need to confirm** have accounts that an administrator makes, those whose
  sign-in provider says that the address is right (`email_verified`), and people
  who join by the link in a mail with an invitation, with the address that it
  went to. When the link of the invitation was passed on in another way, they
  confirm it like others.
- **By hand**, without a mail: Administration, Users, *Mark email as verified*,
  with a filter for those who didn't, or `merganser user confirm NAME`.

## Files

Attachments, release files, packages, large files, logs and artifacts go to the
data directory, or to anything that speaks S3 with `[storage] type = "s3"`.
Repositories always stay on disk.

## Leaving parts out

Set what you don't want to `false` under `[components]`. Good candidates for a
small server are `ci`, `packages`, `pages`, `projects` and `discussions`. What
was stored stays, and comes back with the switch.

A repository can also turn off most of them for itself in its settings.

## In a container

There is a `Dockerfile` and a `compose.yaml`:

```sh
docker compose up -d
docker compose exec merganser merganser user add ada --admin
```

Set the address in `compose.yaml` first. To let jobs run in containers, the
server needs the socket of the container engine, and **whoever holds that socket
holds the machine**. The file has it commented out. A separate machine with
`merganser runner` is the better way. See [CI](ci.md).

## Backups

Everything is in the data directory and, if you use them, in PostgreSQL and the
bucket.

- `secret.key` in the data directory opens stored secrets and two-factor codes,
  `signing.key` signs what the server commits, and `ssh/` has the keys that
  people's machines remember. Keep a copy somewhere safe: without `secret.key` a
  backup of the database can't be read completely.
- With SQLite, stop the server or use `sqlite3 forge.db ".backup copy.db"`, then
  copy the rest. Take the database first and the repositories after it, so that
  no pull request points at a commit that the copy doesn't have.

## Upgrading

Stop the server, take a backup as above, replace the program and start it again.
The start brings the database up to date, and there is no way back.

Coming from a build in which `verify_email` did nothing:

- If your configuration has `verify_email = true`, it works from the first start
  on, for accounts made after it. See [Confirmed addresses](#confirmed-addresses).
- The link that confirms an address works for a day. Those that are on their way
  get a day from the first start on.

Coming from a build from before the evening of 27 December 2026:

- SSH keys that were added in the settings but didn't show there show now.
- Adding a passkey failed at the last moment, after the device had stored it. If
  one is left in a password manager, delete it there, and add a new one.
- Recovery codes for two-factor authentication have 80 random bits now instead of 40. The
  old ones go on working. *New recovery codes* in the settings replaces them.
- The server asks Pwned Passwords about new passwords. See
  [Accounts and getting in](#accounts-and-getting-in) for what goes there and how
  to switch it off.

Coming from a build from before 27 December 2026, the backup matters more, since
two things change by themselves:

- The first start clears away for good what deleted accounts left behind, also
  those that somebody took out of the database by hand. The log has a line for
  each, `cleared away what was left of a deleted account`, with the number of the
  account and how many rows went from which table. See
  [Deleting an account](#deleting-an-account).
- Older builds forgot repeating work after its first round. Workflows with a
  `schedule`, mirrors, the search for runners that went silent and cleaning up
  only ran once after each start. Now they run whenever they are due, so look
  through your schedules first if jobs run in sandboxes that cost money.

## Looking after it

The pages under `/admin` show users, organizations, repositories, background jobs
(which can be run at once or dropped), webhook deliveries, runners and what
happened. `GET /healthz` answers `200` while
the server is well.

| Command | |
| --- | --- |
| `merganser user list` | Accounts |
| `merganser user confirm NAME` | Confirm the email address of somebody without a mail |
| `merganser user suspend NAME` | Lock somebody out; `activate` lets them in again |
| `merganser user delete NAME` | Delete an account with everything it owns, after asking; `--yes` doesn't ask |
| `merganser user drop-two-factor NAME` | For a lost phone |
| `merganser token NAME --scopes repo` | A token for a script |

### Deleting an account

There are four ways, and all of them do the same:

- an administrator, under Administration, Users, in the menu of the person, or
  from a link on their profile;
- people themselves, in their settings under Account, with their password;
- `DELETE /api/v3/admin/users/NAME` with the token of an administrator that has
  the scope `site_admin`, as on GitHub Enterprise Server, or
  `merg api -X DELETE admin/users/NAME`;
- `merganser user delete NAME` on the server.

| Goes with the account | Stays |
| --- | --- |
| Repositories with everything in them, wikis and sites | Issues, pull requests, reviews and comments in places of others, under the name `ghost` |
| Packages, snippets, projects, apps, and secrets and runners of the account | Commits, with the name that is written in them |
| Sessions, tokens, SSH and GPG keys, passkeys, links for a new password | Deploy keys that they added to repositories of others |
| Memberships, stars, reactions, votes, reviews that weren't sent, unused invitations | The audit log, with their name |

Pull requests that they told to merge by themselves wait for somebody else, and
an environment that only they could open stays shut until it gets another
reviewer. The name and the email address are free at once, but no number of an
account is ever used twice. There is no way back, so locking somebody out is
often the better choice.

Two accounts can't go: the only owner of an organization, until it has another
one or is deleted, and the last administrator. With federation, servers that
know the account are told.

Builds from before 27 December 2026, and taking an account out of the database
by hand, left things behind. The server clears those away once, after it was
upgraded, and there is no way back but the backup. Its log says how many rows
went from which table. Repositories stay: the log names them, and they can be
deleted under Administration, Repositories.

## What this was tested with

git 2.43, OpenSSH 10.6, PostgreSQL 16 and Go 1.27.5 on Linux (x86-64). S3 was
tested against a stand-in and against the signature example in Amazon's
documentation, not with a provider.
