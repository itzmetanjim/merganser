# Working with other instances

Off by default. With it, people on one instance can do these things with
repositories on another one, from their own account:

- follow a person or a repository, and star it
- open issues, and comment on issues and pull requests
- copy a repository and offer a pull request from the copy, in either object
  format as long as both sides have the same one
- hear about news, closing, merging and releases

Remote people are shown as `ada@code.example.org`. They have no password here
and can't be given access to a repository.

## Turning it on

```toml
[components]
federation = true

[federation]
mode = "allow"                   # only the listed servers
allow = ["code.example.org"]
```

`mode = "open"` talks to every server that asks. Both sides need it on, and both
need HTTPS and an address that the other can reach. `block` names servers that
are always refused, and administrators can block more on the page "Other
servers" without a restart.

Only public repositories and public accounts take part.

When an account is deleted, its server tells those that know it. They ask back
whether that is true, and then what the account wrote there stays under the name
`ghost`.

## Using it

Paste the address of a repository, an issue or a person of the other instance
into the field under "Other servers" in your own menu. When you are on the other
instance already, its login page has "Do it from there", which leads back home.

To send a change: "Copy it here" makes a copy on your own instance. Push a branch
to it, and "Offer" asks the other side to merge it. Later pushes update the
pull request there.

## How it works

It is ActivityPub with the words of ForgeFed for git hosts. Requests are signed
with a key of the instance, each is accepted once, and everything that others
write is cleaned before it is shown. What the server fetches from others
never goes to private addresses unless `allow_private_hosts` is on.

This was tested between instances of this program, three at a time, in both
object formats. It has not been tried with Forgejo, Mastodon or other software
that speaks ActivityPub.
