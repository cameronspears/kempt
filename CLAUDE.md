# Shipping Kempt

Treat public docs and graphs as part of every release. Do this without waiting for a separate request. Only publish when the owner asks to ship.

## Write for someone trying Kempt today

Follow [PostHog's writing guide](https://posthog.com/handbook/docs-and-wizard/docs-style-guide) and the local Spears writing and design guides when available. Lead with a real problem, show a working command, and explain the tradeoff. Use short sentences and sentence case. Keep the README short. Put the details in [the guide](docs/how-it-works.md).

- Review the README, guide, proof page, command help, and release notes against the actual build. Check prerequisites, install scope, local data, limitations, and rollback.
- Run the examples in a disposable repo. Test the old and new binaries on the same inputs. Keep private project data out of the release. Distinguish scripted workers, model runs, and live agents.
- Update the measurements in [bench/results](bench/results) and their provenance in [measured.json](bench/results/measured.json). Keep historical results dated. Don't present them as tests of the current release.
- Generate both chart themes with `node bench/charts.mjs`. Check the chart labels, alt text, and layout on phones and desktop. Run `node bench/charts.mjs --check`.
- Run the local Spears writing checker on changed copy when available. Get a fresh reader to review the final wording alone.

## Release and verify

Use a release branch. Run `kempt sync` before work and before landing. Review the diff, push the branch, and wait for the pull request checks. Use `kempt land --push` to reach main. Never force-push.

Tag the checked main commit. The [release workflow](.github/workflows/release.yml) builds the Mac and Linux binaries. Check the published notes, README, graphs, downloads, and [installer runs](.github/workflows/installs.yml). Test the upgrade and both directions of `kempt rollback` in a temporary home before upgrading a daily installation. Confirm the command and Git driver agree on the version. Keep the previous working binary.

Review `kempt report --all --days 7` locally for failed steps, slow landings, and team runs that need follow-up. Investigate a failure before turning it into a benchmark. Use a small, anonymized example.
