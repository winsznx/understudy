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
| Sprites API | Custom API | `base_api_url` `https://api.sprites.dev`, `auth_method` `header`, `auth_header_prefix` `Bearer`, `access_token` a Sprites token for your org, `test_url` `https://api.sprites.dev/v1/sprites` | labels: `understudy-keeper` | Listing Sprites, probes, creating the standby, exec, installing the helper, services, checkpoints, labels |
| Box | OAuth | Authorize your Box account. Box asks for read-write even for downloads. | labels: `understudy-box` | Saves and restores, `STATE.md`, incident reports, keeper backups |
| TypeSafe (Jev) | API key | Your TypeSafe API key | labels: `understudy-keeper` | Deciding whether a Sprite is frozen, busy, asleep or hit by platform trouble |
| Ollama Cloud | API key | Your Ollama API key | labels: `understudy-keeper` | Drafting the support report |
| Pushover | API key | A Pushover application token. Your user key goes in Understudy's Settings. | labels: `understudy-box` | Phone notifications, from the keeper and from helpers when the keeper is down |
| Discourse (optional) | User API key | A community.fly.io user API key | labels: `understudy-keeper` | **Post to the Fly forum…**, only when you click it and confirm |

Understudy adds the label `understudy-box` to the keeper and to every watched,
standby and rehearsal Sprite. Box and Pushover use that label because a
connector has one access policy and its labels must all match, so "keeper or
watched Sprite" can't be written as two labels.

The keeper finds connectors by calling `GET /v1/gateway/list` at startup and
when you press **Check connectors again**. To pin a specific connection, set the
matching `UNDERSTUDY_CONN_*` variable (see `.env.example`).

## What each connector is allowed to do

The Sprites API connector can reach every Sprites API path, because the
platform's endpoint rules match paths, not methods. So "never delete a watched
Sprite" can't be enforced by the connector. Understudy enforces it in code:
the only delete call refuses any name that doesn't start with
`understudy-drill-`, before any request is sent. See
[security.md](security.md).
