> [!IMPORTANT]
> An AI agent drafted this change. `alice@example.com` approved it for a pull request in kaddie-ui. kaddie-git-adapter has checked only the paths and that the edits apply.

`ReadyForPR` recorded by `alice@example.com` at 2026-12-01T10:30:00Z.

## Checks

- Base commit: `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`
- Head tree: `bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb`

## Render preview

A preview against the base commit `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`, not what a merge will do.

- Phase: `Unrenderable`
- Renderer: `1.0.0 (helm 4.0.0)`
- Deploy path `web`: 1 create(s), 2 patch(es), 0 delete(s)
- Deploy path `cluster`: not rendered

## Affected deploy paths

- `web`, namespace `shop`
- `cluster`, namespace (none)

## Files changed

- Edit `app/web.yaml`
- Create `.github/ci.yaml`

## Model-generated justification (untrusted)

```
The web Service has no endpoints.
Two replicas fix it.
```
