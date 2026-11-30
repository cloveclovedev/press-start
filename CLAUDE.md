# press-start

press-start is a morning alarm for one person. It decides the wake time from
the first Google Calendar event and an alarm setting, rings a speaker attached
to a home server, reads a Japanese briefing, and escalates until
Withings Sleep reports that the user is out of bed. A small relay on
Cloudflare Workers receives the Withings notifications, and the home service
fetches them outbound.

This repository holds the image and the Compose project. Every value that
belongs to the home server is a variable of the Compose project: device names,
group IDs, the systemd slice (`cgroup_parent`), and the paths of the settings
file and the secrets. A separate private repository sets those values and
holds the host setup (systemd units, secrets, host audio setup).

## Read first

All documents are in Japanese under `docs/ja/`. Start at `docs/ja/index.md`
and read every document that your task touches before you change code.

- `docs/ja/requirements/overview.md` holds the goal, scope, and phases.
- Each area (`alarm/`, `brief/`, `bed/`, `deploy/`, `docs/`) has its requirements page.
- `docs/ja/requirements/technology.md` names each technology and why.
- `docs/ja/requirements/backlog.md` lists what is out of scope for now. Do not
  build those things.
- A design document is one directory for one feature under
  `docs/ja/designs/`. Read the design of a feature before you change its
  code.
- Use the `cumin-trace-docs` skill before you write a requirement or design
  document.

## Rules that you must not break

- Do not change anything under `docs/ja/requirements/` without the
  Maintainer's approval in the conversation.
- Do not commit to `main`. Create a branch for every change.
- Do not read or print secret values: OAuth tokens, API keys, `.env` files.
- This repository is public. Never write calendar contents, personal
  circumstances, Withings user IDs, home network details, or local absolute
  paths in documents, code, tests, fixtures, commits, or pull requests.

## How we work

- Requirement first. Every behavior traces to a requirement such as
  `PS-ALARM-003`. The requirement issue and its implementation issues record
  which requirement a change implements. If no requirement covers a behavior,
  ask.
- Test first. A requirement verified by `test` gets a test that proves it.
- Verify external APIs (Google Calendar, Withings, Cloudflare, Claude,
  VOICEVOX) in their official documentation before use, and say which page you
  checked.

## Code

- Go, standard library first. Module path: `github.com/mkuri/press-start`.
- Feature packages under `internal/<feature>/`; shared provider-neutral code
  in `internal/core/`; shared provider-specific code in `internal/platform/`;
  wiring in `cmd/`. Provider types stop at the adapter boundary.
- Code, comments, test names, commit messages, and pull requests are in
  English. Documents under `docs/ja/` are in Japanese.
- Do not write requirement IDs in code, comments, test names, or
  configuration files such as the `Dockerfile`, `compose.yaml`, and
  workflows. Name them in issues and pull requests. A comment says in its own
  words why the code is the way it is.

## Documents

- Requirements follow the cumin-trace format. Run `cumin-trace check` and
  `scripts/render-diagrams.sh` before you open a pull request.
- Diagrams are PlantUML with English labels; commit the `.puml` and the
  rendered `.svg` together.
- A change of a requirement that does not affect the implementation, such
  as a typo or a rewording, gets the line `Requirement-Unchanged: <ID>` in
  the commit message. cumin-trace then does not show the requirement as
  changed after it was done. The line must be in the message of the squash
  commit on `main`.

## Commits and pull requests

- Conventional Commits, one purpose per pull request.
- A pull request says what changed, how it was checked, and whether documents
  changed.
