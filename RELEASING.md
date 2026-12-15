# Releasing tinvoice

Releases are driven by git tags. **`latest` always means the newest stable release, never the head of `main`.**

## What publishes what

| Event | Workflow | Image tags pushed to `ghcr.io/trevorwinser/tinvoice` |
|---|---|---|
| Push or PR on any branch | `ci.yml` | none (tests, lint, image build + smoke test) |
| Push to `main` | `edge.yml` | `edge`, `sha-<7 chars>` |
| Tag `vX.Y.Z` | `release.yml` | `X.Y.Z`, `X.Y`, `X` (from 1.0 on), **`latest`** + a GitHub Release |
| Tag `vX.Y.Z-rc.N` | `release.yml` | `X.Y.Z-rc.N` only + a GitHub pre-release |

`release.yml` refuses tags that aren't `vMAJOR.MINOR.PATCH[-pre]` or that point at a commit not on `main`. It re-runs the tests before publishing anything.

## Versioning

[SemVer](https://semver.org/):

- **Patch** (`1.0.1`): fixes only.
- **Minor** (`1.1.0`): features, and **anything with a database migration**.
- **Major** (`2.0.0`): breaking changes to configuration or deployment.

Before 1.0, each milestone ships as `v0.N.0` (see `docs/plan.md`).

## Cutting a stable release

The scripts never push. Each step prints the exact command to run next.

1. **Check `main` is ready.** CI is green, and everything user-visible is listed under `## [Unreleased]` in `CHANGELOG.md`.

2. **Prepare the changelog**, from an up-to-date `main`:

   ```sh
   git switch main && git pull --ff-only
   scripts/release.sh prepare 0.1.0        # or: make release-prepare VERSION=0.1.0
   ```

   This creates branch `release/v0.1.0` with one commit that moves the `Unreleased` notes under `## [0.1.0] - <today>`.

3. **Merge it.** Push the branch, open a PR to `main`, wait for CI, and merge.

4. **Tag the merged commit:**

   ```sh
   git switch main && git pull --ff-only
   scripts/release.sh tag 0.1.0            # or: make release-tag VERSION=0.1.0
   git push origin v0.1.0
   ```

5. **Watch the release.** Run `gh run watch`, or open the repo's Actions tab. When it's done, check the new GitHub Release and the image tags on the package page.

6. **Upgrade TrueNAS**, as described in the README's "Upgrading" section.

## Cutting a pre-release

Use a pre-release to try a build on the NAS before calling it stable. There's no changelog step; its notes are the current `Unreleased` section.

```sh
git switch main && git pull --ff-only
scripts/release.sh tag 0.2.0-rc.1
git push origin v0.2.0-rc.1
```

When it's good, release `0.2.0` normally (steps 1–6).

## If something goes wrong

- **The release workflow failed before pushing images** (bad tag, tests failed): delete the tag (`git push origin :refs/tags/vX.Y.Z` and `git tag -d vX.Y.Z`), fix the problem on `main`, and tag again.
- **A bad image was published:** don't re-tag or overwrite a published version. Pin TrueNAS back to the previous version, fix the problem, and release a new patch version.

## One-time setup

- **GHCR visibility:** after the first image is published, open the package (GitHub profile → **Packages** → `tinvoice` → **Package settings**) and set visibility to **Public**, so TrueNAS can pull without credentials. The repository itself can stay private.
- **Branch protection on `main`:** require a pull request and the `ci` checks (`test`, `image`) to pass.
