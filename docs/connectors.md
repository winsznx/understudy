# Connectors

Understudy keeps no third-party API keys. Box, TypeSafe, Ollama Cloud, Pushover and the
optional Discourse connector are all reached through the Sprites connector gateway,
which holds the credential and checks which Sprite is calling:

```
https://api.sprites.dev/v1/gateway/<provider>/<connection_id>/<path>
```

A connector with no access policy refuses every Sprite. When a policy lists both a name
prefix and labels, a Sprite has to match both.

| Connector | Type | What you enter | Access policy | Understudy uses it for |
|---|---|---|---|---|
| Box | OAuth | Authorize your Box account. Box asks for read-write even for downloads. | labels: `understudy-box` | Saves and restores, `STATE.md`, incident reports, keeper backups |
| TypeSafe (Jev) | API key | Your TypeSafe API key | labels: `understudy-keeper` | Deciding whether a Sprite is frozen, busy, asleep or hit by platform trouble |
| Ollama Cloud | API key | Your Ollama API key | labels: `understudy-keeper` | Drafting the support report. Drafting needs paid credits. Without them, the report comes from a template built from the incident record. |
| Pushover | API key | A Pushover application token. Your user key goes on the keeper's setup page. | labels: `understudy-box` | Phone notifications, from the keeper and from helpers when the keeper is down |
| Discourse (optional) | User API key | A community.fly.io user API key | labels: `understudy-keeper` | Post to the Fly forum, only when you click it and confirm |

## Creating them with the script

`scripts/setup-connectors.sh` creates the API-key connectors through the Sprites API,
with the access policies above. Run it on your laptop from the repo root, after
`sprite login`, with `jq` installed and these keys in `.env`:

- `UNDERSTUDY_SETUP_TYPESAFE_KEY`
- `UNDERSTUDY_SETUP_OLLAMA_KEY`
- `UNDERSTUDY_SETUP_PUSHOVER_APP_TOKEN`

```bash
scripts/setup-connectors.sh              # creates TypeSafe, Ollama and Pushover, prints a Box sign-in link
scripts/setup-connectors.sh --policies   # after you approve Box, sets the policy on Box (and on Discourse if you added it)
```

The script hands each key to the `sprite` CLI on stdin, so keys never appear on screen,
in shell history or in the process list. It prints only connector names, IDs and HTTP
statuses, and skips any key that's empty. Once the connectors exist you can clear the
keys from `.env`.

## Creating them in the dashboard

In the Fly dashboard, open your organization, then Connectors, then Add connection. Set
each access policy as in the table. Discourse is only available this way.

## The Sprites API

The Sprites API isn't a connector. Fly refuses a Custom API connector whose base URL is
the Sprites API ("blocked: base URL targets the Sprites API itself"). So the keeper calls
`https://api.sprites.dev` directly with a Sprites token for your org, which it keeps in
`/home/sprite/.understudy/sprites.token` (mode 0600) on the keeper Sprite only. It isn't
in the service env, because service env is readable through the API.

Create the token in the Fly dashboard (your org, Sprites, Tokens). Write it on the keeper
before you run the install script, because the keeper reads it when it starts:

```bash
sprite exec -s understudy-keeper --stdin -- bash -c 'umask 077; mkdir -p ~/.understudy && cat > ~/.understudy/sprites.token' < sprites-token.txt
```

`UNDERSTUDY_SPRITES_TOKEN` overrides the file. On your laptop, it's what the scripts and
the live suite read.

## Labels

Understudy adds the label `understudy-box` to the keeper and to every watched, standby
and rehearsal Sprite. Box and Pushover use that label because a connector has one access
policy and all of its labels must match, so "keeper or watched Sprite" can't be written
as two labels.

| Label | On | Meaning |
|---|---|---|
| `understudy-keeper` | The keeper | May call TypeSafe, Ollama Cloud and Discourse |
| `understudy-box` | Every Sprite Understudy manages | May call Box and Pushover |
| `understudy-watched` | Watched Sprites | Understudy is watching it |
| `understudy-standby` | Standbys | Asleep, waiting to step in |
| `understudy-frozen` | A Sprite Understudy stepped in for | Left untouched for Fly support |
| `understudy-demo` | Demo Sprites | Shown on `/demo`, and the only Sprites a simulated freeze or the freeze reproduction will touch |

## Discovery

The keeper finds connectors by calling `GET /v1/gateway/list` at startup and when you
press Check connectors again. To pin a specific connection, set the matching
`UNDERSTUDY_CONN_*` variable (see [.env.example](../.env.example)).

## Never deleting a watched Sprite

The keeper's Sprites token can call every Sprites API path. So "never delete a watched
Sprite" is enforced in code: the only delete call refuses any name that doesn't start
with `understudy-drill-`, before any request is sent. See [security.md](security.md).
