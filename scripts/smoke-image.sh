#!/usr/bin/env bash
# smoke-image.sh <image>: proves that an image works, locked down as in compose.yaml. It downloads
# two freely licensed clips through the HTTP API, one of them into Shows, and checks what lands on
# disk. With JELLYFIN=1 it then has a real Jellyfin scan the result. Needs docker, curl and jq.
set -euo pipefail
image=$1
clip="https://commons.wikimedia.org/wiki/File:Big_Buck_Bunny_Trailer_400p.ogv"
episode_clip="https://commons.wikimedia.org/wiki/File:Launch_of_Skylab.ogv"
work=$(mktemp -d)
network="dlish-smoke-$$"
base=http://127.0.0.1:18425
cleanup() {
  status=$?
  if [ $status != 0 ]; then
    docker logs "$network-app" 2>&1 | tail -60 || true
    docker logs "$network-jellyfin" 2>&1 | grep -vE 'Migration|coders|filters|Loaded' | tail -60 || true
  fi
  docker rm -f "$network-app" "$network-jellyfin" >/dev/null 2>&1 || true
  docker network rm "$network" >/dev/null 2>&1 || true
  rm -rf "$work" 2>/dev/null || true
  exit $status
}
trap cleanup EXIT
docker network create "$network" >/dev/null
mkdir "$work/config" "$work/media" "$work/jellyfin"

start() {
  docker run -d --name "$network-app" --network "$network" -p 127.0.0.1:18425:8425 \
    --user "$(id -u):$(id -g)" --read-only --tmpfs /tmp --cap-drop ALL \
    --security-opt no-new-privileges:true \
    -v "$work/config:/config" -v "$work/media:/media" "$image" >/dev/null
  for _ in $(seq 60); do curl -fsS "$base/api/v1/health" >/dev/null 2>&1 && return; sleep 1; done
  echo "dlish did not start"; return 1
}
api() { # api <method> <path> [json]
  curl -sS --fail-with-body -b "$work/jar" -c "$work/jar" -X "$1" "$base/api/v1$2" \
    -H "Origin: $base" -H 'Content-Type: application/json' ${3:+-d "$3"}
}

arrive() { # arrive <item>: waits until it is filed
  local now state
  for _ in $(seq 120); do
    now=$(api GET "/items/$1"); state=$(jq -r .data.state <<<"$now")
    [ "$state" = have ] && return
    [ "$(jq -r '.data.job.state // ""' <<<"$now")" = needs_user ] && break
    sleep 1
  done
  jq .data <<<"$now"; return 1
}

echo "== start and sign in"
start
api GET /health | jq -c .data
api POST /setup '{"username":"smoke","password":"correct horse battery"}' >/dev/null
api GET /status | jq -c '.data | {version, ytdlp, problems: [.libraries[].problem]}'

echo "== look up and download"
lookup=$(api POST /lookup "$(jq -n --arg url "$clip" '{url: $url}')")
jq -c '.data | {title: .media.title, goes_to: .destination}' <<<"$lookup"
item=$(api POST /items "$(jq -c '{lookup_id: .data.id}' <<<"$lookup")" | jq .data.id)
arrive "$item"
(cd "$work/media" && find . -type f | sort)
video=$(find "$work/media" -name '*.mkv' | head -1)
[ -s "$video" ] && [ -s "${video%.mkv}.nfo" ] && [ -s "${video%.mkv}.info.json" ]
want=$(jq -r '.data.destination | ([.root] + .folders + [.file_name]) | join("/")' <<<"$lookup")
[ "/media${video#"$work/media"}" = "$want" ] || { echo "previewed $want"; exit 1; }
[ -z "$(find "$work/media" -path '*/.dlish/*' -type f)" ] || { echo "staging was left behind"; exit 1; }

echo "== an episode in Shows"
shows=$(api GET /libraries | jq '.data[] | select(.name == "Shows") | .id')
episode=$(api POST /lookup "$(jq -n --arg url "$episode_clip" '{url: $url}')")
arrive "$(api POST /items "$(jq -c --argjson library "$shows" '{lookup_id: .data.id, library_id: $library}' <<<"$episode")" | jq .data.id)"
(cd "$work/media/shows" && find . -type f | sort)
episode_nfo=$(find "$work/media/shows" -name '*.nfo' ! -name tvshow.nfo | head -1)
[ -s "$episode_nfo" ] && [ -s "${episode_nfo%.nfo}.mkv" ]

echo "== it plays, in every way"
plays() { # plays <path>: fetches one address of the video and says how much came
  curl -sS --fail -b "$work/jar" "$base$1" | wc -c
}
playback=$(api GET "/items/$item/playback")
jq -c '.data | {ways: [.ways[] | {kind, type}], seconds: .video.duration_seconds}' <<<"$playback"
jq -e '[.data.ways[].kind] | index("convert")' <<<"$playback" >/dev/null
while read -r kind url; do
  url=${url/\{viewer\}/smoke-viewer}; url=${url/\{at\}/20}
  if [ "$kind" = file ]; then
    [ "$(plays "$url")" = "$(stat -c %s "$video")" ] || { echo "the file did not arrive whole"; exit 1; }
    continue
  fi
  folder_url=${url%/*}
  list=$(curl -sS --fail -b "$work/jar" "$base$url")
  last=$(grep -c '^#EXTINF' <<<"$list")
  middle=$((last / 2))
  header=$(plays "$folder_url/header.mp4?from=$middle") piece=$(plays "$folder_url/$middle.m4s")
  echo "$kind: $last pieces, header $header bytes, piece $middle $piece bytes"
  [ "$header" -gt 500 ] && [ "$piece" -gt 1000 ] || exit 1
done < <(jq -r '.data.ways[] | .kind + " " + .url' <<<"$playback")
# ffmpeg must be gone soon after the viewer is, although there was more to convert.
api DELETE "/items/$item/convert/smoke-viewer" >/dev/null
sleep 2
docker top "$network-app" | grep -i '[f]fmpeg' && { echo "ffmpeg still runs"; exit 1; }

echo "== the tools inside"
docker exec "$network-app" sh -c 'yt-dlp --version; deno --version | head -1; ffmpeg -version | head -1; id'

echo "== private addresses are refused"
refused=$(curl -sS -b "$work/jar" -X POST "$base/api/v1/lookup" -H "Origin: $base" \
  -H 'Content-Type: application/json' -d '{"url":"http://169.254.169.254/latest/meta-data/x.mp4"}')
jq -e '.error.class == "blocked"' <<<"$refused" >/dev/null || { echo "$refused"; exit 1; }

echo "== restart keeps everything"
time docker stop -t 60 "$network-app" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$network-app")" = 0 ] || { echo "unclean exit"; exit 1; }
docker rm "$network-app" >/dev/null; start
[ "$(api GET "/items/$item" | jq -r .data.state)" = have ]

if [ "${JELLYFIN:-}" = 1 ]; then
  echo "== Jellyfin reads it"
  docker run -d --name "$network-jellyfin" --network "$network" -p 127.0.0.1:18096:8096 \
    -v "$work/media:/media:ro" jellyfin/jellyfin:12.4 >/dev/null
  jelly=http://127.0.0.1:18096
  auth='MediaBrowser Client="smoke", Device="ci", DeviceId="ci", Version="1"'
  for _ in $(seq 90); do curl -fsS "$jelly/Startup/User" >/dev/null 2>&1 && break; sleep 1; done
  jf() { curl -sS --fail-with-body -X "$1" "$jelly$2" -H "Authorization: $auth" -H 'Content-Type: application/json' ${3:+-d "$3"}; }
  jf POST /Startup/Configuration '{"UICulture":"en-US","MetadataCountryCode":"US","PreferredMetadataLanguage":"en"}'
  jf GET /Startup/User >/dev/null
  jf POST /Startup/User '{"Name":"smoke","Password":"smoke"}'
  jf POST /Startup/Complete
  login=$(jf POST /Users/AuthenticateByName '{"Username":"smoke","Pw":"smoke"}')
  auth="$auth, Token=\"$(jq -r .AccessToken <<<"$login")\""
  # Jellyfin scans once by itself when it starts. A library added during that scan can miss its own.
  scan() { jf GET /ScheduledTasks | jq -r '.[] | select(.Key == "RefreshLibrary") | .State + " " + (.LastExecutionResult.EndTimeUtc // "never")'; }
  for _ in $(seq 60); do first=$(scan); [[ $first == "Idle 2"* ]] && break; sleep 1; done
  echo "Jellyfin's own first scan: $first"
  folder=$(jq -r .data.destination.root <<<"$lookup")
  jf POST "/Library/VirtualFolders?name=Videos&collectionType=homevideos&refreshLibrary=true" \
    "$(jq -n --arg path "$folder" '{LibraryOptions: {PathInfos: [{Path: $path}]}}')"
  title=$(jq -r .data.media.title <<<"$lookup")
  # Jellyfin lists a video under its file name first, and reads the NFO a moment later.
  shows_title() { jq -e --arg title "$title" '.Items | length == 1 and .[0].Name == $title' <<<"$found" >/dev/null; }
  for _ in $(seq 30); do
    found=$(jf GET "/Items?recursive=true&includeItemTypes=Video,Movie&fields=Overview,Path,ProviderIds&userId=$(jq -r .User.Id <<<"$login")")
    shows_title && break; sleep 2
  done
  jq -c '.Items[] | {Name, Type, ProviderIds, PremiereDate, Images: .ImageTags}' <<<"$found"
  shows_title || {
    echo "Jellyfin should show one video called: $title"
    echo "Scan before: $first. Scan now: $(scan)"
    jq -c . <<<"$found"
    cat "${video%.mkv}.nfo"
    exit 1
  }
  # Shows, with online lookups off as the README says.
  jf POST "/Library/VirtualFolders?name=Shows&collectionType=tvshows&refreshLibrary=true" \
    '{"LibraryOptions": {"PathInfos": [{"Path": "/media/shows"}], "TypeOptions": [
      {"Type": "Series", "MetadataFetchers": [], "ImageFetchers": []},
      {"Type": "Season", "MetadataFetchers": [], "ImageFetchers": []},
      {"Type": "Episode", "MetadataFetchers": [], "ImageFetchers": []}]}}'
  nfo() { sed -n "s:.*<$1>\\(.*\\)</$1>.*:\\1:p" "$episode_nfo"; }
  is_episode() {
    jq -e --arg title "$(nfo title)" --arg show "$(nfo showtitle)" --argjson season "$(nfo season)" --argjson number "$(nfo episode)" \
      '.Items | length == 1 and (.[0] | .Name == $title and .SeriesName == $show and .ParentIndexNumber == $season and .IndexNumber == $number)' \
      <<<"$found" >/dev/null
  }
  for _ in $(seq 30); do
    found=$(jf GET "/Items?recursive=true&includeItemTypes=Episode&fields=Path,ProviderIds&userId=$(jq -r .User.Id <<<"$login")")
    is_episode && break; sleep 2
  done
  jq -c '.Items[] | {Name, SeriesName, ParentIndexNumber, IndexNumber, ProviderIds, PremiereDate}' <<<"$found"
  is_episode || { echo "Jellyfin should show this episode:"; cat "$episode_nfo"; jq -c . <<<"$found"; exit 1; }
fi
echo "SMOKE TEST PASSED"
