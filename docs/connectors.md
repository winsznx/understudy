# Connectors

Understudy keeps no API keys. Every third-party call goes through the Sprites
connector gateway, which holds the credential and checks which Sprite is
calling:

```
https://api.sprites.dev/v1/gateway/<provider>/<connection_id>/<path>
```

Create these in the Fly dashboard (your organization, then **Connectors**, then
**Add connection**). A connector with no access policy refuses every Sprite.
When a policy lists both a name prefix and labels, a Sprite has to match both.

| Connector | Type | What you enter | Access policy | Understudy uses it for |
|---|---|---|---|---|
| Box | OAuth | Authorize your Box account. Box asks for read-write even for downloads. | labels: `understudy-box` | Saves and restores, `STATE.md`, incident reports, keeper backups |
| TypeSafe (Jev) | API key | Your TypeSafe API key | labels: `understudy-keeper` | Deciding whether a Sprite is frozen, busy, asleep or hit by platform trouble |
| Ollama Cloud | API key | Your Ollama API key | labels: `understudy-keeper` | Drafting the support report |
| Pushover | API key | A Pushover application token. Your user key goes in Understudy's Settings. | labels: `understudy-box` | Phone notifications, from the keeper and from helpers when the keeper is down |
| Discourse (optional) | User API key | A community.fly.io user API key | labels: `understudy-keeper` | **Post to the Fly forum…**, only when you click it and confirm |

**The Sprites API is not a connector.** The platform refuses a Custom API
connector whose base URL is the Sprites API ("blocked: base URL targets the
Sprites API itself"). So the keeper calls `https://api.sprites.dev` directly
with a Sprites token for your org, which it keeps in
`/home/sprite/.understudy/sprites.token` (mode 0600) on the keeper Sprite
only. It's not in the service env, because service env is readable through
the API. Create the token in the Fly dashboard (your org, Sprites, Tokens)
and write it on the keeper with:

```bash
sprite exec -s understudy-keeper --stdin -- bash -c 'umask 077; cat > ~/.understudy/sprites.token' < token.txt
```

Understudy adds the label `understudy-box` to the keeper and to every watched,
standby and rehearsal Sprite. Box and Pushover use that label because a
connector has one access policy and its labels must all match, so "keeper or
watched Sprite" can't be written as two labels.

The keeper finds connectors by calling `GET /v1/gateway/list` at startup and
when you press **Check connectors again**. To pin a specific connection, set the
matching `UNDERSTUDY_CONN_*` variable (see `.env.example`).

## Never deleting a watched Sprite

The keeper's Sprites token can call every Sprites API path. So "never delete
a watched Sprite" is enforced in code:
the only delete call refuses any name that doesn't start with
`understudy-drill-`, before any request is sent. See
[security.md](security.md).
