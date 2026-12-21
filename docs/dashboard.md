# The dashboard, for moderators (v0)

You were given a dashboard account so you can look after game servers without
SSH. This page covers what works today.

## Getting an account

The operator sends you a single-use invite link. Open it, choose your own
password (at least 12 characters), add the shown secret to your authenticator
app, and prove one code. Nobody else ever knows your password or your
authenticator secret — if either is lost, the operator resets the account and
sends a fresh link.

## Signing in

1. Open the dashboard address your operator gave you.
2. Enter your email and password, then the 6-digit code from your
   authenticator app. There is no way around the code: no authenticator, no
   session. If you lost it, the operator resets it from the host
   (`sudo gvm user reset you@example.com --totp`) and you enrol again.
3. Five wrong passwords lock the account for fifteen minutes. The lock clears
   itself; a reset is only needed for a lost factor.

Sessions last 12 hours; **Sign out** ends one early. If yours runs out just as
you press a button, you are asked to sign in again and brought back to the
page you were on with a note that nothing was changed — press it again.

## What you see

Every server on the host, each with a coloured label you can read at a glance
— **Running**, **Starting**, **Stopping**, **Updating**, **Installing**,
**Setting up**, **Stopped**, **Not set up** or **Needs attention** — and,
when there is more to say, its state in plain words:
"Starting up and loading the world…", "This server keeps crashing as it
starts. The server operator needs to check the logs." Servers that need
attention are listed first. When something needs the machine's owner, the
sentence says so; you are never handed a shell command you cannot run.

The list and each server's page keep themselves current: there is no need to
reload to see a restart finish. If the page cannot refresh — you were signed
out, or the dashboard lost its connection — it says so above the status
instead of quietly showing an old one.

## What you can do

Depends on your role (ask the operator; `gvm user roles` on the host prints
the whole table):

- **viewer** — look at everything above, change nothing.
- **operator** — the moderator role: **Start**, **Stop** and **Restart**
  buttons on the servers you were granted. Stop and Restart walk the game's
  save ladder, exactly like the operator's own `sudo gvm stop` — the world is
  saved first, every time. After you press one, the page says what was asked
  for and the status follows along as it happens.
- A button your role cannot use is shown greyed out with the reason beneath
  it, not hidden. While a backup or update holds a server, lifecycle actions
  answer "a job holds this server" with the job's own description — try again
  when it finishes.

Restore, rebuild, mod edits and settings are not in the dashboard in this
release, by design: the actions with no undo stay with the operator.

## The console

The console page streams the server's output live, with the last 200 lines
replayed when you open it. A dropped connection resumes itself where it left
off; when some lines are gone for good it says "— N lines skipped —" rather
than pretending nothing happened. A stopped server shows its state above the
pane instead of a dead feed, and a feed that has dropped says so — "Connection
lost — reconnecting…", or a prompt to reload if you were signed out — rather
than looking like a quiet server.

With the operator role you also get a send box; a viewer reads the console and
is told the box is not theirs. It takes one command at a time, and it refuses
`quit`, `stop`, `shutdown` and `exit` outright: **use the Stop button** on the
server's page (the link above the pane goes there) — that path saves the world
first, and a typed `quit` does not. A refused command is answered right there
on the console page. Everything you send is recorded with your name in the
server's own console log.

## When the dashboard is down

Nothing happens to the game servers. They are supervised by systemd, not by
the dashboard, and the operator can do everything over SSH. If you see the
"datastore is down" page, the servers are still running — tell the operator
and carry on playing.
