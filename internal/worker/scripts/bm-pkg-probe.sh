# Asks apt whether the guest's package sources offer packages, using only sources the control side has already filtered
# (internal/pkgmirror). stdin is a gzip tar in base64 holding sources.list, sources.list.d, trusted.gpg.d and keys, the
# guest's keyrings. PKGS is the packages to ask about, separated by spaces, each name or name@word, where word must appear
# in the name of a source that offers it. apt reads only the private directory, so the worker's own apt state and sources
# are not touched, and it must verify every signature: nothing unauthenticated is accepted. It follows no redirect, so it
# contacts only the hosts the filter kept, as bm-driver-fetch.sh does.
# Ubuntu's and Debian's public mirrors can be slow from a worker, so the package lists are read through IBM's own mirror
# when the guest's sources use those hosts and it answers (apt-mirror.sh, which the worker puts in front of this script,
# as for bm-driver-fetch.sh); if apt fails on it, the guest's own sources are tried once. Each apt update may take
# FETCH_SECONDS (default 600), so a slow mirror cannot hold the check for tens of minutes.
# The output is one line per package: pkg <name>[@word] yes|no. When apt could not read the package lists, a line
# probe-failed <why> comes first, and every package is no.
PKGS="${PKGS:-}"
a="${APT_DIR:-/run/v2v-bm-apt}"
FETCH_SECONDS="${FETCH_SECONDS:-600}"
cleanup() { rm -r -f "$a"; }
cleanup
mkdir -p "$a" || exit 1
trap cleanup EXIT
base64 -d | tar -xzf - -C "$a" --no-same-owner 2>/dev/null
find "$a" -type l -delete
mkdir -p "$a/sources.list.d" "$a/trusted.gpg.d" "$a/keys" "$a/state/lists/partial" "$a/cache/archives/partial"
[ -f "$a/sources.list" ] || : > "$a/sources.list"
drop_unsafe_source_names
: > "$a/status"
mirror_rewrite || via=
set -- -o "Dir::Etc::sourcelist=$a/sources.list" -o "Dir::Etc::sourceparts=$a/sources.list.d" \
  -o "Dir::Etc::trustedparts=$a/trusted.gpg.d" -o Dir::Etc::trusted=/dev/null -o "Dir::State=$a/state" \
  -o "Dir::Cache=$a/cache" -o "Dir::State::status=$a/status" -o Debug::NoLocking=1 \
  -o APT::Get::AllowUnauthenticated=false -o Acquire::AllowInsecureRepositories=false \
  -o Acquire::AllowDowngradeToInsecureRepositories=false -o Acquire::http::AllowRedirect=false
# refresh: one apt update on the current sources; sets why when it fails.
refresh() {
  timeout "$FETCH_SECONDS" apt-get "$@" -q update > /dev/null 2>&1 && return 0
  if [ "$?" -eq 124 ]; then why="timed out after $FETCH_SECONDS seconds"; else why="apt reported an error"; fi
  return 1
}
refreshed=no
why=
refresh "$@" && refreshed=yes
if [ "$refreshed" = no ] && [ -n "$via" ]; then
  tried=$why
  restore_guest_sources
  refresh "$@" && refreshed=yes
fi
if [ "$refreshed" = no ]; then
  msg="apt could not read the package lists of the guest's sources: $why"
  [ -z "$tried" ] || msg="$msg; IBM's mirror $IBM_MIRROR was tried first and failed ($tried), then the guest's own sources were used"
  echo "probe-failed $msg"
fi
for p in $PKGS; do
  name=${p%%@*}
  word=
  case "$p" in *@*) word=${p#*@} ;; esac
  ok=no
  if [ "$refreshed" = yes ]; then
    out=$(apt-cache "$@" policy "$name" 2>/dev/null)
    cand=$(printf '%s\n' "$out" | sed -n 's/^ *Candidate: *//p' | head -n 1)
    if [ -n "$cand" ] && [ "$cand" != "(none)" ]; then
      ok=yes
      if [ -n "$word" ] && ! printf '%s\n' "$out" | grep -q -- "$word"; then ok=no; fi
    fi
  fi
  echo "pkg $p $ok"
done
exit 0
