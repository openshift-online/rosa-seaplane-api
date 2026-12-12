<!-- Tables from rosa-seaplane docs/design/cluster-upgrades-examples.md for standalone Go test runs. -->


## Part 1: Channels and Default Z


### Examples

| # | Releases in channel (oldest → newest) | Z-offset | Day-offset | minVersion | Default | Rules |
| --- | ---------------------------------------------------------------------------------------- | -------- | ---------- | ----------------------------- | -------------------- | ------------------------------------------------------------------------------------- |
| 1 | 13, 14, 15 | 0 | 0 | – | 15 | D4, D5 |
| 2 | 13, 14, 15 | 1 | 0 | – | 14 | D4, D5 |
| 3 | 13, 14, 15 _(excluded)_ | 0 | 0 | – | 14 | D2, D5 |
| 4 | 13, 14, 15 _(excluded)_ | 1 | 0 | – | 14 | D4: the landing point counts from 15 although it is excluded |
| 5 | 13, 14 _(excluded)_, 15 | 1 | 0 | – | 13 | D5: never above the landing point, so eligible 15 is not chosen |
| 6 | 12, 13 _(excluded)_, 14 _(excluded)_, 15 | 1 | 0 | – | 12 | D5 |
| 7 | 13, 14 _(excluded)_, 15 _(excluded)_, 16 _(excluded)_, 17 _(excluded)_, 18 | 0 | 0 | – | 18 | D2: the interval `[4.20.14, 4.20.18)` excludes 14 to 17 |
| 8 | 13, 14 _(excluded)_, 15 _(excluded)_, 16 _(excluded)_, 17 _(excluded)_, 18 | 1 | 0 | – | 13 | D2, D5 |
| 9 | 13 _(excluded)_, 14 _(excluded)_, 15 | 1 | 0 | – | none, blocked (page) | D5, D8 |
| 10 | 13 _(excluded)_, 14 _(excluded)_, 15 _(excluded)_ | 0 | 0 | – | none, blocked (page) | D5, D8 |
| 11 | 13, 14, 15 _(excluded; was the default)_ | 0 | 0 | – | 14 | D2, D5, D9 |
| 12 | 13, 14 _(excluded; was the default)_, 15 | 1 | 0 | – | 13 | D5, D9 |
| 13 | 13, 14, 15 _(SLO breach alert firing)_ | 0 | 0 | – | 15 | D9 |
| 14 | 13, 14, 15 _(CI failed)_ | 0 | 0 | – | 14 | D2 |
| 15 | 13 _(CI failed)_, 14 _(CI failed)_, 15 _(CI failed)_ | 0 | 0 | – | none, blocked (page) | D2, D8 |
| 16 | 13, 14, 15 _(no CI result)_ | 0 | 0 | – | 14 | D2: no result is not a pass |
| 17 | 13, 14, 15 _(1 day old)_ | 0 | 0 | – | 15 | D3: every release is aged at day-offset 0 |
| 18 | 13, 14, 15 _(1 day old)_ | 0 | 2 | – | 14 | D3, D5 |
| 19 | 13, 14, 15 _(2 days old)_ | 0 | 2 | – | 15 | D3: exactly the day-offset counts |
| 20 | 13, 14, 15 _(2 days old)_ | 0 | 1 | – | 15 | D3 (region A) |
| 21 | 13, 14, 15 _(2 days old)_ | 0 | 5 | – | 14 | D3, D5 (region B, same releases as #20) |
| 22 | 13, 14 _(3 days old)_, 15 _(1 day old)_ | 1 | 2 | – | 14 | D4: the landing point counts from 15 although it is too new; D5 |
| 23 | 13, 14 _(1 day old)_, 15 _(1 day old)_ | 1 | 2 | – | 13 | D3, D5 |
| 24 | 13 _(1 day old)_, 14 _(1 day old)_, 15 _(1 day old)_ | 0 | 2 | – | none, blocked (page) | D5, D8 |
| 25 | 13, 14, 15 _(1 day old in stable-4.20; 10 days old in fast-4.20)_ | 0 | 3 | – | 14 | D3: only time in this channel counts |
| 26 | 15 | 1 | 0 | – | none, blocked (page) | D4: 15 − 1 = 14 is below the oldest listed patch; D8 |
| 27 | 13, 14 | 3 | 0 | – | none, blocked (page) | D4, D8 |
| 28 | 11, 12, 13, 15 _(14 never in the channel)_ | 2 | 0 | – | 13 | D4: 15 − 2 = 13 |
| 29 | _(no releases)_ | 0 | 0 | – | none, blocked (page) | D4, D8 |
| 30 | 13, 14, 15 | 1 | 0 | 13 | 14 | D6 |
| 31 | 13, 14, 15 | 1 | 0 | 14 | 14 | D6 |
| 32 | 13, 14, 15 | 1 | 0 | 15 | 15 | D7: the floor overrides the Z-offset |
| 33 | 13, 14, 15 _(1 day old)_, 16 _(1 day old)_ | 0 | 2 | 15 | 15 | D7: the floor overrides the day-offset and lands on the floor release, not the newest |
| 34 | 13, 15 _(1 day old)_, 16 _(1 day old)_ | 0 | 2 | 14 | 13 (page) | D7: 14 is not listed; D5 |
| 35 | 13, 14, 15 _(excluded)_, 16 | 1 | 0 | 15 | 14 (page) | D7: the floor release is excluded |
| 36 | 13, 14, 15 _(excluded)_ | 1 | 0 | 15 | 14 (page) | D7 |
| 37 | 13, 14, 15 | 1 | 0 | 16 | 14 (page) | D7: 16 is not listed |
| 38 | 13, 14, 15 _(CI failed)_, 16 | 3 | 0 | 15 | 13 (page) | D7: the floor release failed CI; D4, D5 |
| 39 | 13, 14, 15 _(no CI result)_, 16 | 3 | 0 | 15 | 15 | D7: a missing CI result does not block the floor release |
| 40 | 13, 14, 15 _(CI failed)_, 16 _(1 day old)_ | 0 | 2 | 15 | 14 (page) | D5, D7 |
| 41 | 13 _(1 day old)_, 14 _(1 day old)_, 15 _(1 day old)_ | 0 | 2 | 14 | 14 | D7: applies when there is no normal candidate |
| 42 | 13, 14, 15 _(excluded; was the default)_ | 1 | 0 | 15 | 14 (page) | D7, D9 |
| 43 | 13, 14, 15, 16, 17 | 1 | 0 | 15 | 16 | D6 |
| 44 | _(Cincinnati unreachable; the default was 14)_ | 1 | 0 | – | 14 (warn) | D1 |
| 45 | 13, 14, 15 | 1 | 0 | `4.20` _(not a full version)_ | 14 (page) | D7 |
| 46 | 13, 14, 15 _(listed twice, with two different images)_ | 0 | 0 | – | 14 | D2 |
| 47 | 13, 14, 15 _(blocked only for upgrades from 10–12)_ | 0 | 0 | – | 14 | D2: any `blocked-edges` entry targeting 15 excludes it |
| 48 | 13, 14, 15 _(CI failed)_ | 1 | 0 | – | 14 | D4: the landing point counts from 15 although it failed CI; D5 |
| 49 | 15 _(no cluster uses the channel)_ | 1 | 0 | – | none, blocked (warn) | D4, D8: a new stable channel with one release does not page |
| 50 | 13 _(excluded)_, 14 _(excluded)_, 15 _(excluded)_; _the channel requires a feature gate_ | 0 | 0 | – | none, blocked (warn) | D5, D8 |

### Channel discovery

| # | Situation | Channel object | Rules |
| 51 | Cincinnati lists stable-4.21 | exists and is enabled; Z-offset 1, from `stable-4\..*` | G1, G2 |
| 52 | Cincinnati lists candidate-4.22 | none: no entry matches | G2 |
| 53 | Cincinnati lists stable-4.20 | exists and is enabled; Z-offset 0, because `stable-4\.20` comes first | G1 |
| 54 | Cincinnati stops listing stable-4.19 | `Listed` is False, so it is disabled: no default, not selectable (`Disabled`); clusters on it stay; SRE paged if clusters use it | G3, D8 |
| 55 | GitOps drops `fast-4\..*` while Cincinnati still lists fast-4.21 | `Allowed` is False, so it is disabled | G3 |
| 56 | Both of the above happen to one channel | both conditions are False; it is disabled | G3 |
| 57 | Cincinnati lists stable-4.19 again | `Listed` is True; it is enabled and its default is computed again | G3 |
| 58 | Cincinnati cannot be read | conditions and default unchanged | G3, D1 |
| 59 | The allowlist holds only `stable-4\.2`; Cincinnati lists stable-4.20 | none: a pattern must match the whole name | G1 |
| 60 | stable-4.19 is disabled, has no default, and its installs have closed | `Selectable` is False with reason `Disabled` | G4 |

### Nightly and candidate examples

| # | Channel and releases, oldest → newest | Z-offset | Default | Rules |
| --- | ------------------------------------------------------------------- | -------- | ----------- | -------------------------------------------- |
| 61 | nightly-4.21: n1, n2, n3 | 0 | n3 | G2, D4 |
| 62 | nightly-4.21: n1, n2, n3 _(CI failed)_ | 0 | n2 | D2, D5 |
| 63 | nightly-4.21: n1, n2, n3 _(no CI result yet)_ | 0 | n2 | D2: our nightly run has not finished |
| 64 | nightly-4.21: n1, n2, n3; Sippy also reports n4, which OCP rejected | 0 | n3 | G2: only accepted nightlies are listed |
| 65 | candidate-4.22: 4.22.0-ec.1, 4.22.0-ec.2, 4.22.0-rc.1 | 0 | 4.22.0-rc.1 | D4: version order |
| 66 | candidate-4.22: 4.22.0-ec.1, 4.22.0-ec.2, 4.22.0-rc.1 | 1 | 4.22.0-ec.2 | D4: the Z-offset counts listed releases here |
| 67 | nightly-4.21 while Sippy cannot be read; the default was n2 | 0 | n2 (warn) | D1 |

## Part 2: Upgrade lifecycle

**Illustrative config:** `minReadyDuration` = 60s, `upgradeSuccessfulTimeout` = 45s. `MAX_CONCURRENT_UPGRADES` has a free slot unless a row says otherwise.

#### T1: Happy path

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ----------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | --------------------------- |
| 0s | Targeted; `.spec.release.image` set to 14 | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Upgrading → Soaking |
| 90s | Healthy for 60s since Successful(14) | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |
| 7d | No change | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L5: started never decreases |

#### T2: Stuck at the boundary, then recovers

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ----------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | ----------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 44s | Not healthy on 14 | Targeted(14) | held | 0 | 0 | 1 | L3: still Upgrading |
| 45s | Not healthy on 14 | Targeted(14) | held | 1 | 0 | 1 | L3: Upgrading → Stuck; the timeout is inclusive |
| 120s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Stuck → Soaking |
| 180s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |

#### T3: Stuck, never recovers

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | -------------------------------- | ------------ | ---- | ----- | ---------- | ------- | ----------------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 45s | Not healthy on 14 | Targeted(14) | held | 1 | 0 | 1 | L3: Upgrading → Stuck |
| 7d | Still not healthy; no SRE action | Targeted(14) | held | 1 | 0 | 1 | L9: only soaking, a pin, or deletion ends the attempt |

#### T4: Health lost once during soak

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | --------------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | ----------------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Upgrading → Soaking |
| 45s | Loses health | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: Soaking → Interrupted |
| 75s | Healthy again | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: Interrupted → Re-soaking; the soak clock restarts |
| 90s | Healthy; 60s after Successful(14), but 15s since recovery | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: still Re-soaking |
| 135s | Healthy for 60s since 75s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Re-soaking → Soaked |

#### T5: Health lost twice during soak

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | -------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | ---------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Upgrading → Soaking |
| 40s | Loses health | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: Soaking → Interrupted |
| 50s | Healthy again | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: Interrupted → Re-soaking |
| 100s | Loses health again, 50s after recovery | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: Re-soaking → Interrupted |
| 110s | Healthy again | Targeted(14), Successful(14) | held | 0 | 1 | 1 | L3: Interrupted → Re-soaking |
| 170s | Healthy for 60s since 110s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Re-soaking → Soaked |

#### T6: Controller restart past the stuck timeout

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ---------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | -------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 20s | Controller stops | Targeted(14) | held | – | – | – | L7 |
| 50s | Controller restarts; cluster not healthy on 14 | Targeted(14) | held | 1 | 0 | 1 | L2, L3: Upgrading → Stuck at 45s |
| 60s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Stuck → Soaking |
| 120s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |

#### T7: Cluster becomes healthy while the controller is down

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ---------------------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | ------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 20s | Controller stops | Targeted(14) | held | – | – | – | L7 |
| 30s | Healthy on 14, not yet seen by the controller | Targeted(14) | held | – | – | – | L2 |
| 50s | Controller restarts; the cluster reports healthy on 14 since 30s | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L2: Successful(14) is dated 30s |
| 90s | Healthy for 60s since 30s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |

#### T8: `.status.default` advances while in flight, then the next upgrade

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ------------------------------------------ | ---------------------------------------- | ---- | ----- | ---------- | --------- | ------------------------------------ |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 14:1 15:0 | L1 |
| 20s | `.status.default` becomes 15 | Targeted(14) | held | 0 | 0 | 14:1 15:0 | L7 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 14:1 15:0 | L3: Upgrading → Soaking |
| 90s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 14:1 15:0 | L3: Soaking → Soaked |
| 100s | Next reconcile, slot free: targeted at 15 | Targeted(15), Successful(14), Soaked(14) | held | 0 | 0 | 14:1 15:1 | L10, L1 |
| 100s | Alternative: next reconcile, region at cap | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 14:1 15:0 | L10: a new attempt needs a free slot |

#### T9: Target excluded in Cincinnati while in flight

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ---------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | ---------------------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 20s | Cincinnati excludes 14; `.status.default` becomes 13 | Targeted(14) | held | 0 | 0 | 1 | L7: the attempt continues onto excluded 14 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Upgrading → Soaking |
| 90s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |
| 100s | Next reconcile: running 14, default 13 | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L10: the default never moves a cluster to an older release |

#### T10: Target excluded while stuck

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ---------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | --------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 45s | Not healthy on 14 | Targeted(14) | held | 1 | 0 | 1 | L3: Upgrading → Stuck |
| 60s | Cincinnati excludes 14; `.status.default` becomes 13 | Targeted(14) | held | 1 | 0 | 1 | L7 |
| 300s | SRE fixes the cluster in place; healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Stuck → Soaking |
| 360s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |

#### T11: SRE pin to a newer Z while in flight

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ---------------------------------------------------- | ---------------------------------------- | ---- | --------- | ---------- | --------- | ----------------------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 14:1 15:0 | L1 |
| 45s | Not healthy on 14 | Targeted(14) | held | 14:1 15:0 | 0 | 14:1 15:0 | L3: Upgrading → Stuck |
| 60s | SRE sets `seaplane.io/pin-version: 4.20.15` | Targeted(15) | held | 0 | 0 | 14:1 15:1 | L6: a new attempt in the same slot; stuck for 14 drops to 0 |
| 104s | Not healthy on 15, 44s after the new attempt started | Targeted(15) | held | 0 | 0 | 14:1 15:1 | L3: still Upgrading |
| 120s | Healthy on 15 | Targeted(15), Successful(15) | held | 0 | 0 | 14:1 15:1 | L3: Upgrading → Soaking |
| 180s | Healthy for 60s | Targeted(15), Successful(15), Soaked(15) | free | 0 | 0 | 14:1 15:1 | L3: Soaking → Soaked |
| 200s | Pin still set; `.status.default` still 14 | Targeted(15), Successful(15), Soaked(15) | free | 0 | 0 | 14:1 15:1 | L10: a pinned cluster follows only its pin |

#### T12: SRE rollback pin to the previous release during soak

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | -------------------------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | --------- | ------------------------------------------------------------------------------------ |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 13:0 14:1 | L1 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 13:0 14:1 | L3: Upgrading → Soaking |
| 40s | Loses health | Targeted(14), Successful(14) | held | 0 | 13:0 14:1 | 13:0 14:1 | L3: Soaking → Interrupted |
| 60s | SRE sets `seaplane.io/pin-version: 4.20.13` | Targeted(13), Successful(14) | held | 0 | 0 | 13:1 14:1 | L6: a new attempt; soak_stuck for 14 drops to 0. L4: Successful(14) no longer counts |
| 90s | Healthy on 13 | Targeted(13), Successful(13) | held | 0 | 0 | 13:1 14:1 | L3: Upgrading → Soaking |
| 150s | Healthy for 60s | Targeted(13), Successful(13), Soaked(13) | free | 0 | 0 | 13:1 14:1 | L3: Soaking → Soaked |
| 200s | SRE removes the pin; next reconcile, slot free: targeted at 14 again | Targeted(14), Successful(13), Soaked(13) | held | 0 | 0 | 13:1 14:1 | L10, L1. L5: this cluster already counts for 14 |

#### T13: Pin to the running release before the cluster left it

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ------------------------------------------- | ---------------------------------------- | ---- | --------- | ---------- | --------- | ------------------------------------------------------------ |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 13:0 14:1 | L1 |
| 45s | Still running 13; not healthy on 14 | Targeted(14) | held | 13:0 14:1 | 0 | 13:0 14:1 | L3: Upgrading → Stuck |
| 60s | SRE sets `seaplane.io/pin-version: 4.20.13` | Targeted(13), Successful(13) | held | 0 | 0 | 13:1 14:1 | L6. L3: Successful(13) is dated 60s, the new attempt's start |
| 120s | Healthy on 13 for 60s since 60s | Targeted(13), Successful(13), Soaked(13) | free | 0 | 0 | 13:1 14:1 | L3: Soaking → Soaked |

#### T14: Pin removed while in flight

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | -------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | -------------------------------------------- |
| 0s | Targeted by the pin | Targeted(15) | held | 0 | 0 | 1 | L1 |
| 20s | SRE removes the pin; `.status.default` is 14 | Targeted(15) | held | 0 | 0 | 1 | L7: the attempt to 15 continues |
| 30s | Healthy on 15 | Targeted(15), Successful(15) | held | 0 | 0 | 1 | L3: Upgrading → Soaking |
| 90s | Healthy for 60s | Targeted(15), Successful(15), Soaked(15) | free | 0 | 0 | 1 | L3: Soaking → Soaked |
| 100s | Next reconcile: running 15, default 14 | Targeted(15), Successful(15), Soaked(15) | free | 0 | 0 | 1 | L10: stays on 15 until the default passes it |

#### T15: Healthy on a release other than the target

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ------------------- | ------------ | ---- | ----- | ---------- | ------- | --------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 30s | Healthy on 13 | Targeted(14) | held | 0 | 0 | 1 | L4: Successful is written only for the target |
| 45s | Still healthy on 13 | Targeted(14) | held | 1 | 0 | 1 | L3: Upgrading → Stuck |

#### T16: Cluster deleted while in flight

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | --------------------------------------------------------------- | ------------ | ---- | ----- | ---------- | ------- | -------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 45s | Not healthy on 14 | Targeted(14) | held | 1 | 0 | 1 | L3: Upgrading → Stuck |
| 60s | Deletion requested; the Cluster still exists while cleanup runs | Targeted(14) | free | 0 | 0 | 1 | L8 |
| 120s | Cluster gone | – | free | 0 | 0 | 1 | L5: started still counts the deleted cluster |
| 150s | Controller restarts | – | free | 0 | 0 | 1 | L5: started is stored |

#### T17: Upgrades disabled while in flight, then a pin

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ------------------------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | --------- | ---------------------------------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 14:1 15:0 | L1 |
| 20s | Upgrades disabled for the cluster | Targeted(14) | held | 0 | 0 | 14:1 15:0 | L7: the attempt continues |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 14:1 15:0 | L3: Upgrading → Soaking |
| 90s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 14:1 15:0 | L3: Soaking → Soaked |
| 100s | `.status.default` becomes 15 | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 14:1 15:0 | L10: no attempt towards the channel target while upgrades are disabled |
| 120s | The account sets `seaplane.io/pin-version: 4.20.15` through the API | Targeted(15), Successful(14), Soaked(14) | held | 0 | 0 | 14:1 15:1 | L10: a pin-driven attempt still starts; N3 |

#### T18: The same release targeted twice

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ---------------------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | --------- | --------------------------------------------------------------------------------------------------------------------------- |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 13:0 14:1 | L1 |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 13:0 14:1 | L3: Upgrading → Soaking |
| 40s | SRE pins 13 | Targeted(13), Successful(14) | held | 0 | 0 | 13:1 14:1 | L6 |
| 45s | SRE changes the pin to 14; still healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 13:1 14:1 | L6. L4: the Successful(14) of 30s does not count, so a new one is written, dated 45s. L5: the cluster already counts for 14 |
| 90s | Healthy on 14 since 30s; 45s since the new attempt started | Targeted(14), Successful(14) | held | 0 | 0 | 13:1 14:1 | L3: still Soaking |
| 105s | Healthy for 60s since 45s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 13:1 14:1 | L3: Soaking → Soaked |

#### T19: Pin names an unknown release

| Time | Event | Conditions | Slot | stuck | soak_stuck | started | Rules |
| ---- | ------------------------------------------- | ---------------------------------------- | ---- | ----- | ---------- | ------- | ------------------------------------------------------ |
| 0s | Targeted | Targeted(14) | held | 0 | 0 | 1 | L1 |
| 20s | SRE sets `seaplane.io/pin-version: 4.20.99` | Targeted(14) | held | 0 | 0 | 1 | L6: unknown release, so nothing changes; SRE is warned |
| 30s | Healthy on 14 | Targeted(14), Successful(14) | held | 0 | 0 | 1 | L3: Upgrading → Soaking |
| 90s | Healthy for 60s | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L3: Soaking → Soaked |
| 100s | Pin still names 4.20.99 | Targeted(14), Successful(14), Soaked(14) | free | 0 | 0 | 1 | L10: no new attempt; the warning continues (L6) |

### Slot order examples

**Illustrative setting:** `unhealthyUpgradeWarnAfter` = 7 days. Each row has one free slot. Cluster IDs sort as a < b < c < d < e.
| # | Waiting clusters, with time waited | Gets the slot | Rules |
| --- | ------------------------------------------------------------------------ | ----------------------------------------------- | ------------------------------- |
| O1 | a (3h), b (1h) | a | L12: longest waiting first |
| O2 | a (3h), b (1h, pinned) | b | L12: pins first |
| O3 | a (3h), c (1h, EUS walk in progress) | c | L12: EUS walks before the rest |
| O4 | b (1h, pinned), c (5h, EUS walk in progress) | b | L12: pins before EUS walks |
| O5 | a (2h), d (2h) | a | L12: a tie goes to the lower ID |
| O6 | a (3h); e is behind its channel target but has been unhealthy for 9 days | a; e is not waiting, and SRE is warned about it | L11 |
| O7 | a (3h), e (1h, pinned, unhealthy) | e | L11: a pin needs no health; L12 |

## Part 3: Installs, channel changes and end of life


### Install examples

| # | Request | Result | Rules |
| --- | ----------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------- | ----------- |
| A1 | channel stable-4.20 | installs 4.20.15 | N1, N2 |
| A2 | no channel | rejected | N1 |
| A3 | channel stable-4.20 and a raw image; the account has the raw-image gate | installs the raw image | N1, N3 |
| A4 | a raw image and no channel; the account has the raw-image gate | rejected | N1 |
| A5 | channel stable-4.20 and a raw image | rejected: no raw-image gate | N3 |
| A6 | channel stable-4.20 and pin 4.20.13; the account has the pin gate | installs 4.20.13 with the pin label | N3 |
| A7 | channel stable-4.20 and pin 4.20.99; the account has the pin gate | rejected: unknown release | N3 |
| A8 | channel stable-4.20, a raw image and a pin; the account has both gates | rejected | N4 |
| A9 | channel stable-4.20 and a raw image; stable-4.20 has no Default Z; the account has the raw-image gate | rejected: the channel is not selectable | N1, C1, D8 |
| A10 | channel stable-4.20 with upgrades disabled; the account has that gate | installs 4.20.15 and is never upgraded automatically | N2, N3, L10 |
| A11 | channel fast-4.21, which requires a feature gate the account lacks | rejected | N1, C1 |
| A12 | after install, the account changes the pin to 4.20.15 through the API; it has the pin gate | the cluster is upgraded to 4.20.15 | N3, L6, L10 |
| A13 | after install, a customer account tries to set the pin through the API | rejected: no pin gate. Only SRE can pin the cluster, through a ZOA TA | N3 |
| A14 | after install, the account pins 4.20.99 through the API; it has the pin gate | rejected: unknown release | N3 |

### Channel change examples

| # | Running | From | To | Situation | Result | Rules |
| --- | ------- | ----------- | ----------- | --------------------------------------------------- | ----------------------------------------------- | --------------------------------------------------- |
| M1 | 4.20.13 | stable-4.20 | stable-4.20 | – | no change | C2 |
| M2 | 4.20.13 | stable-4.20 | fast-4.20 | no acknowledgements given | accepted | C3: same minor, no further checks |
| M3 | 4.20.13 | stable-4.20 | fast-4.20 | fast-4.20 has no Default Z | rejected | C1, D8 |
| M4 | 4.20.13 | stable-4.20 | stable-4.21 | – | accepted | C4 |
| M5 | 4.20.13 | stable-4.20 | stable-4.21 | a required acknowledgement is missing | rejected | C4 |
| M6 | 4.20.13 | stable-4.20 | stable-4.21 | a node pool runs 4.18 | rejected | C6: three minors below 4.21 |
| M7 | 4.20.13 | stable-4.20 | stable-4.21 | a node pool reports no version | rejected | C6 |
| M8 | 4.20.13 | stable-4.20 | stable-4.21 | no node pools | accepted | C6 |
| M9 | 4.20.13 | stable-4.20 | stable-4.21 | the account lacks the channel's feature gate | rejected | C1 |
| M10 | 4.20.13 | stable-4.20 | stable-4.21 | stable-4.21's installs have closed | rejected | C1, E1 |
| M11 | 4.20.13 | stable-4.20 | stable-4.22 | – | rejected | C3: two minors to a non-EUS channel |
| M12 | 4.20.13 | eus-4.20 | eus-4.22 | – | accepted | C5 |
| M13 | 4.20.13 | eus-4.20 | eus-4.22 | stable-4.21 has no Default Z | rejected | C5 |
| M14 | 4.20.13 | eus-4.20 | eus-4.22 | a node pool runs 4.19 | rejected | C6: fine for 4.21, three minors below 4.22 |
| M15 | 4.20.13 | eus-4.20 | eus-4.22 | stable-4.21's installs have closed | accepted | C5: the intermediate channel need not be selectable |
| M16 | 4.21.3 | stable-4.21 | stable-4.20 | – | rejected | C3: lower minor |
| M17 | 4.20.13 | eus-4.20 | eus-4.24 | – | rejected | C3: more than two minors |
| M18 | 4.20.13 | stable-4.20 | stable-5.0 | – | rejected | C3: different major |
| M19 | 4.20.13 | stable-4.20 | stable-4.21 | an upgrade to 4.20.14 is in flight | accepted; the upgrade to 4.20.14 finishes first | C7 |
| M20 | 4.20.13 | stable-4.20 | stable-4.21 | SRE override; a required acknowledgement is missing | accepted | C9 |
| M21 | 4.20.13 | stable-4.20 | stable-4.21 | SRE override; a node pool runs 4.18 | rejected | C9, C6 |

#### T20: EUS walk after M12

| Time | Event | Channel target | Running | Slot | Rules |
| ---- | ----------------------- | ------------------------ | ------- | ---- | ----------------------------- |
| 0 | Channel set to eus-4.22 | 4.21.7, from stable-4.21 | 4.20.13 | free | C5, C8 |
| 0 | Targeted at 4.21.7 | 4.21.7, from stable-4.21 | 4.20.13 | held | L10, L1 |
| 1h | Soaked on 4.21.7 | 4.22.1, from eus-4.22 | 4.21.7 | free | L3; C8: the distance is now 1 |
| 1h | Targeted at 4.22.1 | 4.22.1, from eus-4.22 | 4.21.7 | held | L10, L1 |
| 2h | Soaked on 4.22.1 | 4.22.1, from eus-4.22 | 4.22.1 | free | L3 |
**Illustrative settings:** `eolNoticeLeadTime` = 30 days, `eolFlipMargin` = 10 days. D is `eolDate`.

#### Flip decisions

| # | Situation | Outcome | SRE | Rules |
| --- | -------------------------------------------------------------------------------------------- | ---------------------------------------------- | ---- | ---------------------------------- |
| F1 | runs 4.20.15 | moved to stable-4.21 | – | E5 |
| F2 | runs 4.20.16; 4.20.16 was excluded after the cluster reached it, so the Default Z is 4.20.15 | moved to stable-4.21 | – | E5: newer than the dying Default Z |
| F3 | runs 4.20.13 and waits for a free slot | stays until it reaches 4.20.15, then moves | – | E5, E7 |
| F4 | an upgrade to 4.20.15 is in flight | stays until it soaks, then moves | – | E5, E7 |
| F5 | pinned to 4.20.13 | stays | page | E5, E6, E7 |
| F6 | every remaining Z in stable-4.20 is excluded, so it has no Default Z | stays | page | E5, E6, E7 |
| F7 | stable-4.21 has no Default Z | stays | page | C1, E7 |
| F8 | a node pool runs 4.18 | stays | page | C6, E7 |
| F9 | the notice is still undelivered and D − 30d has passed | no flip time; stays | page | E4, E7 |
| F10 | eus-4.20 is dying; the cluster runs its Default Z; stable-4.21 has a Default Z | moved to eus-4.22, walking through stable-4.21 | – | E5, C5, C8 |
| F11 | D has passed, and the cluster is still on stable-4.20 for any reason | stays | page | E6, E7 |
| F12 | the customer already moved the cluster to stable-4.21 | nothing happens; it is not on a dying channel | – | E5 |

#### T21: Normal migration

| Time | Event | `.spec.channel` | Running | Notice | SRE | Rules |
| ------- | ----------------------------------------- | --------------- | ------- | -------------------------- | --- | -------------------------------------------------------------------- |
| D − 60d | `installsClosedDate` passes | stable-4.20 | 4.20.13 | – | – | E1: stable-4.20 is no longer selectable; the cluster keeps upgrading |
| D − 50d | Upgraded to the dying channel's Default Z | stable-4.20 | 4.20.15 | – | – | L10 |
| D − 40d | Notice delivered | stable-4.20 | 4.20.15 | delivered; flip at D − 10d | – | E3, E4 |
| D − 10d | Flip | stable-4.21 | 4.20.15 | delivered | – | E5 |
| D − 10d | Targeted at 4.21.7 | stable-4.21 | 4.20.15 | delivered | – | C8, L10 |
| D − 9d | Soaked on 4.21.7 | stable-4.21 | 4.21.7 | delivered | – | L3 |

#### T22: Late notice

| Time | Event | `.spec.channel` | Running | Notice | SRE | Rules |
| ------- | --------------------------------- | --------------- | ------- | --------- | ---- | ---------------------------------------- |
| D − 40d | Notice cannot be delivered | stable-4.20 | 4.20.15 | retrying | – | E3 |
| D − 30d | Still undelivered | stable-4.20 | 4.20.15 | retrying | page | E7: no flip time, and D − 30d has passed |
| D − 20d | Notice delivered; flip at D + 10d | stable-4.20 | 4.20.15 | delivered | page | E4; E7: the flip time is after D |
| D + 10d | Flip | stable-4.21 | 4.20.15 | delivered | – | E5 |

#### T23: Pinned cluster

| Time | Event | `.spec.channel` | Running | Notice | SRE | Rules |
| ------- | ---------------------------------------- | --------------- | ------- | -------------------------- | ---- | ------------------------------------------------------------ |
| D − 60d | `installsClosedDate` passes | stable-4.20 | 4.20.13 | – | page | E2: the pin alert now pages |
| D − 40d | Notice delivered | stable-4.20 | 4.20.13 | delivered; flip at D − 10d | page | E3, E2 |
| D − 10d | Flip time; pinned, so not moved | stable-4.20 | 4.20.13 | delivered | page | E5, E7 |
| D − 5d | SRE removes the pin; targeted at 4.20.15 | stable-4.20 | 4.20.13 | delivered | – | L10; E7: upgrading towards the dying Default Z does not page |
| D − 4d | Soaked on 4.20.15; flipped | stable-4.21 | 4.20.15 | delivered | – | E5 |

## Part 4: CI results


### Examples

| # | Run | Sources | Rules |
| --- | --------------------------------------------------------------- | -------------------------------------------------------------------------- | ---------------------------------------------------------------- |
| X1 | nightly for 4.21 | 4.21.1, 4.21.3, 4.21.5 | V1 |
| X2 | candidate 4.21.6 | 4.21.1, 4.21.3, 4.21.5 | V1 |
| X3 | candidate 4.22.0-rc.1, a Y+1 target | 4.21.1, 4.21.3, 4.21.5 | V1: no fleet release is on 4.22 yet; 4.20.13 is two minors below |
| X4 | candidate 4.21.6; a cluster reaches 4.21.4 after the run starts | 4.21.1, 4.21.3, 4.21.5. The run's result stands; 4.21.4 joins the next run | V1, V3 |
| # | Runs for the payload, oldest → newest | CI result | Rules |
| --- | -------------------------------------------------- | --------------------------------------------------- | ------------------------------------------- |
| R1 | passed | passed | V3 |
| R2 | pending | none, which is not a pass | V2, V3 |
| R3 | passed, then pending | passed | V3: a pending run changes nothing |
| R4 | passed, then failed | failed | V3: the newer result replaces the older one |
| R5 | failed, then passed | passed | V3 |
| R6 | passed 90 days ago, nothing since | passed | V3: results never expire |
| R7 | one run: 11 of 12 pairings passed, 1 still running | the run is pending; the payload result is unchanged | V2 |
| R8 | one run: 1 pairing failed, 3 still running | the run has failed | V2 |
