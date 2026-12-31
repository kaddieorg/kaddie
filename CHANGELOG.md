# Changelog

## [0.2.0](https://github.com/kaddieorg/kaddie/compare/v0.1.0...v0.2.0) (2026-12-31)


### Features

* change git through reviewed pull requests ([#41](https://github.com/kaddieorg/kaddie/issues/41)) ([744911d](https://github.com/kaddieorg/kaddie/commit/744911d815685cdbf204267c1172050d83c72109))
* **git-adapter:** support GitHub and GitLab, and GitHub App credentials ([#42](https://github.com/kaddieorg/kaddie/issues/42)) ([850e959](https://github.com/kaddieorg/kaddie/commit/850e95969afb9d8c3a3807d2a0c4193388f7d732))
* read proposals and the read-scope manager ([#28](https://github.com/kaddieorg/kaddie/issues/28)) ([d5ee240](https://github.com/kaddieorg/kaddie/commit/d5ee24066d01f4fb89c79e2b0fdcc249deacf8cd))
* **tools:** external tool sources over http and mcp (Phase 9, v1.1) ([#33](https://github.com/kaddieorg/kaddie/issues/33)) ([c11c95e](https://github.com/kaddieorg/kaddie/commit/c11c95e7107951a6bb9e07d12b177422460f2842))
* **tools:** OAuth sources, trigger metrics and hardening ([#37](https://github.com/kaddieorg/kaddie/issues/37)) ([67c8c9d](https://github.com/kaddieorg/kaddie/commit/67c8c9d735a60b7711afe84f43de9f90a508e04b))
* **triggers:** watch, schedule and webhook triggers with the workbench ([#30](https://github.com/kaddieorg/kaddie/issues/30)) ([bfbef00](https://github.com/kaddieorg/kaddie/commit/bfbef00a38b1ff5f40c1aac10b34d365243aa897))
* **ui:** inbox, resource views, policy simulator and change timeline ([#34](https://github.com/kaddieorg/kaddie/issues/34)) ([7db8dec](https://github.com/kaddieorg/kaddie/commit/7db8deca38e96b073633c214ddcc4c57c8609cb6))
* **ui:** rebuild the web app on the v1 design ([#39](https://github.com/kaddieorg/kaddie/issues/39)) ([4225b16](https://github.com/kaddieorg/kaddie/commit/4225b162a767fdd853f4cf3b9afc215afab97aca))
* **ui:** stop a multistep proposal before a request it can't check ([#38](https://github.com/kaddieorg/kaddie/issues/38)) ([4beb4f0](https://github.com/kaddieorg/kaddie/commit/4beb4f0d559942e19b4cfe4d34dbfe041a26798a))


### Bug Fixes

* **ci:** drop the release-as pin so release-please bumps past 0.1.0 ([#31](https://github.com/kaddieorg/kaddie/issues/31)) ([4e6dde1](https://github.com/kaddieorg/kaddie/commit/4e6dde187b89fd8e54f64daa84b6f29a35c5b65b))
* **kubetest:** copy the type list so one test can't change another's ([#32](https://github.com/kaddieorg/kaddie/issues/32)) ([e0148cf](https://github.com/kaddieorg/kaddie/commit/e0148cf00c1ddea925fad4b6dd78fb0ef8cca1bd))
* **tools:** refuse proposals with exec, attach, portforward or proxy requests ([#36](https://github.com/kaddieorg/kaddie/issues/36)) ([0f2809e](https://github.com/kaddieorg/kaddie/commit/0f2809ebce3e92502ab57122862ab0b35f026906))
* **ui:** keep Secret values and connect subresources out of the proposal preview ([#35](https://github.com/kaddieorg/kaddie/issues/35)) ([13eb081](https://github.com/kaddieorg/kaddie/commit/13eb081e5d23df16019ad2d0cdd48f702eb64a60))

## 0.1.0 (2026-12-19)


### Features

* **chart:** install and upgrade the CRDs as chart templates ([#18](https://github.com/kaddieorg/kaddie/issues/18)) ([698ca8e](https://github.com/kaddieorg/kaddie/commit/698ca8e880186bee493449194b0fe26926ee4409))
* **ci:** release pipeline with release-please, signed images and chart (T6.12) ([#19](https://github.com/kaddieorg/kaddie/issues/19)) ([7aed71a](https://github.com/kaddieorg/kaddie/commit/7aed71af3aa20433de4b0c311fca581ce050f03e))


### Bug Fixes

* **ci:** log in to ghcr for cosign before signing the chart ([#22](https://github.com/kaddieorg/kaddie/issues/22)) ([9cac7e8](https://github.com/kaddieorg/kaddie/commit/9cac7e832af4bb33ba18377027fbb6bef67ed30e))
* tls with cert manager ([#21](https://github.com/kaddieorg/kaddie/issues/21)) ([a7bcbac](https://github.com/kaddieorg/kaddie/commit/a7bcbaccbc7172c9dfc3bde32ee1df93d6c56bfd))

## Changelog

Do not edit directly. Entries are generated from merged PR titles by release-please.
