# Example profiles

Real-world profiles for two public repositories, written by hand from their
contributing guides. They show the fields `gh assistant bind` drafts and the
ones you usually tune afterwards (`scan`, `verify`).

| File | Repository | Notable rules |
|---|---|---|
| `persona.json` | nwverse/persona | claim comment before implementing (`Claim:/Plan:/ETA:/Agent:`), renew within 24h, merge the base branch, never force-push; `scan.skipScopes` skips client-side `type(scope): ...` issues |
| `botmux.json` | deepcoldy/botmux | claim optional, `type(scope): ...` commits with Chinese descriptions, bun verify commands |

To use one, copy its object into the `profiles` map of your config under an
ID of your choice and add that ID to `repos`:

```json
{ "repos": ["persona"], "profiles": { "persona": { "upstream": "nwverse/persona", "...": "..." } } }
```
