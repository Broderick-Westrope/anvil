# anvil-gui

A read-only Rune GUI over Anvil's serve contract. `README.md` covers what it shows and how to run it. The contract lives in the Anvil repo: `plans/completed/design-2026-12-16-serve-contract.md` (wire), `spec-2026-12-17-serve-v1-catalogue.md` and `design-2026-12-17-serve-contract-v1.md` (entities, merging), `design-2026-12-18-anvil-hosts.md` (hosts, run dir).

## Code map

- `src/api.rs`: the contract types the GUI reads, all `#[serde(default)]` so additive changes never break decoding.
- `src/discovery.rs`: the data dir and the live endpoints in `run/`, by host lock.
- `src/wire.rs`: hand-rolled HTTP/1.1 over the Unix socket, the SSE parser, and `follow`, which keeps a stream open with cursor resume and reconnect backoff.
- `src/live.rs`: a `rune::task::serve` supervisor rescans every second and keeps one stream thread per endpoint; updates go down a channel and the waker fires.
- `src/model.rs`: merges entities by key across endpoints and derives the queue and the per-chief lead list as pure functions. Most logic and tests are here.
- `src/app.rs`: state, scenes, `setup` (starts `live`) and `poll` (drains the channel). `src/ui.rs`: the three panes. `src/theme.rs`: the blend mockup's dark palette, type and icons. `src/fixture.rs`: the two-endpoint model scenes and tests use.

## Commands

- `cargo test`: unit tests, wire tests against a fake server on a temp socket, headless runtime tests, and `tests/snapshot.rs`, which renders every scene to `target/snapshots/`.
- `cargo clippy --all-targets -- -D warnings`
- Look at a change: `cargo run -- --scene queue --snap target/out.png`.

## Rune

- Pinned to rev `abcaf8e87`; every `[patch.crates-io]` line uses the same rev. Toolchain 1.99.1.
- `Color` is linear-light: convert sRGB hex through `theme::rgb`.
- `App::headless_runtime` runs `setup`, so tests build the app from `State::fixture` (no data dir), which starts nothing.
