# press-start

A morning alarm for one person. It picks the wake time from the first event in
Google Calendar and an alarm setting, plays music on a speaker attached to a
home server, reads the upcoming schedule aloud in Japanese, and keeps ringing,
louder each round, until a Withings Sleep sensor reports that the user is out
of bed.

The documents are in Japanese. Start at
[docs/ja/index.md](docs/ja/index.md). They follow the
format of [cumin-trace](https://github.com/cloveclovedev/cumin-trace), and
`cumin-trace check` runs on every pull request.

The documentation site of cumin-trace (Astro and Starlight) shows the
documents, with a page that shows the progress of each requirement.
`cumin-trace site` writes the site template to `.cumin-trace/site/`, which git
ignores. The `cumin-trace site` workflow builds it on every push to `main` and
once a day, and stores the result as the artifact `site`. The `cumin-trace
site check` workflow builds and checks it on every pull request. To see it
locally, run `cumin-trace site`, then `npm --prefix .cumin-trace/site ci` and
`npm --prefix .cumin-trace/site run dev`.

`go check` also runs on every pull request. It runs gofmt, `go build`,
`go vet`, and `go test`.

## Run with Docker Compose

`compose.yaml` runs the image `ghcr.io/cloveclovedev/press-start`. It holds
no value of the home server. Set these variables before `docker compose up`.

| Variable | Required | Meaning |
|---|---|---|
| `PRESS_START_TAG` | no | Tag of the image. Default: `latest`. |
| `PRESS_START_AUDIO_GID` | yes | Group ID that owns `/dev/snd` on the host. |
| `PRESS_START_CGROUP_PARENT` | no | Parent cgroup (`cgroup_parent`). Empty: the Docker default. |
| `PRESS_START_CONFIG_DIR` | yes | Host directory with `settings.toml`. It is mounted read-only at `/config`. |
| `PRESS_START_ALSA_DEVICE` | yes | ALSA device of `mpv` (`--audio-device=alsa/<device>`). |
| `PRESS_START_ALSA_MIXER_CARD` | yes | ALSA card of `amixer -c`. |
| `PRESS_START_ALSA_MIXER_CONTROL` | yes | Mixer control that `amixer` sets. |
| `TZ` | yes | Time zone of the wake time. |
| `PRESS_START_GOOGLE_CLIENT_SECRET` | yes | Host file of the Google OAuth client JSON. It is the Compose secret `google_client`. |
| `PRESS_START_GOOGLE_TOKEN_SECRET` | yes | Host file of the Google refresh token. It is the Compose secret `google_token`. |
| `PRESS_START_MONITOR_URL_SECRET` | yes | Host file of the Healthchecks.io ping URL. It is the Compose secret `monitor_url`. |
| `PRESS_START_VOICEVOX_CGROUP_PARENT` | no | Parent cgroup (`cgroup_parent`) of the VOICEVOX engine. Empty: the Docker default. |
| `PRESS_START_VOICEVOX_MEM_LIMIT` | yes | Memory limit (`mem_limit`) of the VOICEVOX engine, for example `2g`. |
| `PRESS_START_VOICEVOX_CPUS` | yes | CPU limit (`cpus`) of the VOICEVOX engine, for example `2`. |

The service runs as UID 10001 and GID 10001. The host must let this UID read
`settings.toml` and the sound file in `PRESS_START_CONFIG_DIR`, and enter that
directory (the `x` permission), for example with mode `0755` on the directory
and `0644` on the files.

Compose mounts each secret read-only at `/run/secrets/<name>`, and gives the
service only the paths, in `PRESS_START_GOOGLE_CLIENT_FILE`,
`PRESS_START_GOOGLE_TOKEN_FILE`, and `PRESS_START_MONITOR_URL_FILE`. No
secret value is in the environment. The host must let UID 10001 read the
secret files. Every host file must exist, or `docker compose up` does not
start the container. The service reads the two Google
files when it needs a new access token (about once an hour), and after each
failed calendar read. A Google file in the container that is unreadable or wrong
does not stop the service: it records `calendar read failed`, decides the wake time from the
last events that it read (with none, from the alarm setting only), and tries
the file again at the next read.

The service reads the ping URL of the monitor once at start. It sends a
success at start and at each `[monitor] interval` of the settings, or a
failure while a failure lasts. A ping URL file that is unreadable, empty, or
not a URL does not stop the service: it records `monitor url unreadable`
without the contents, and runs without notifications. Healthchecks.io then
reports the silence. When the first load of the settings fails, the service
sends the failure `settings file unreadable` with the reason, without the
path, and ends with code 1.

The project name is fixed to `press-start` in `compose.yaml`, so every copy
of the file runs the same project.

The second service, `voicevox`, runs the VOICEVOX engine
(`voicevox/voicevox_engine:cpu-0.25.2`) for the spoken briefing. It
publishes no port on the host. It is only on the network `voicevox`, which
has no route to the internet (`internal: true`). `press-start` is on that
network and on `default`, and reaches the engine at the fixed URL
`http://voicevox:50021` in `PRESS_START_VOICEVOX_URL`. The service needs
this variable, and stops with its name when it is missing or is not an
`http` or `https` URL with a host.

The service prepares the briefing while the alarm sound plays, and plays it
once right after the sound, on the same speaker at the same volume. It waits
for the speech for at most `[brief] max_speech_wait` of the settings (default
`30s`, from `0s` to `5m`). A speech that fails, or that is not ready in time,
records `briefing failed`, and the briefing is skipped. A briefing play
that lasts longer than 5 minutes is stopped and recorded the same way.

`docker compose config` stops with an error when a required variable is not
set.

## Get the Google refresh token

The service reads Google Calendar with a refresh token. Get the token once on
a computer with a browser:

1. In Google Cloud, create an OAuth client of the type "Desktop app", and
   download its JSON file.
2. Run `go run ./cmd/press-start auth -client <path of the JSON file>`.
3. Open the URL that the command prints, and give consent.
4. Store the token that the command prints in the secret manager.

The command asks for `calendar.events.readonly` only. It listens on
`127.0.0.1` on a free port for the redirect of the browser, and uses PKCE
(proof key for code exchange). It prints the token once to standard output
and writes it to no file.

## Credits

The briefing uses the voice VOICEVOX:四国めたん.

- VOICEVOX terms of use: https://voicevox.hiroshiba.jp/term/
- Terms of the voice of 四国めたん: https://zunko.jp/con_ongen_kiyaku.html

## Releases

A release is a git tag `vX.Y.Z` on a commit of `main`. Create it as a GitHub
release. Releases before the phase v0.1 is complete are `v0.0.Z`. The
`image` workflow adds the version as a tag to the image that `main` already
built for that commit, so the release image is the image of that commit. It
does not move `latest`.

A deployment names a release, or the full SHA of a commit of `main` when it
needs a commit between releases. The same name selects both `compose.yaml`
and the image tag.
