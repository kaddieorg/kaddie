> [!IMPORTANT]
> An AI agent drafted this change. `alice@example.com` approved it for a pull request in kaddie-ui. kaddie-git-adapter has checked only the paths and that the edits apply.

`ReadyForPR` recorded by `alice@example.com` at 2026-12-01T10:30:00Z.

## Checks

- Base commit: `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`
- Head tree: `bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb`

## High risk

> [!CAUTION]
> kaddie-git-adapter's checks flagged these edits:
>
> - `.github/ci.yaml` (HighRiskPath): The edit touches a CI/CD definition.
>
> This list leaves out what only kaddie-ui checks: the protections on the objects that the files declare and that the render produces, and whether a deploy path uses each file.

### Model-generated risk explanation (untrusted)

```
The pipeline deploys the change.
```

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
