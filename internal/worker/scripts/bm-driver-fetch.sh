# Fetches the network card driver packages of a guest bound for a bare metal server into the worker's cache, before
# switchover (spec 3.6 step 5, 3.7, D125). Nothing is written to the copied disks: the guest's dpkg status is read with
# guestfish --ro, and apt runs in a private directory on the worker.
# stdin is the gzip tar in base64 that bm-pkg-probe.sh takes: package sources the control side has already filtered
# (internal/pkgmirror) and the guest's keyrings; KEYS_DIR is the folder the filter named Signed-By keys under. apt must
# verify every signature and may not follow a redirect, so it contacts only the hosts the filter kept.
# DEVS is the copied disks (boot disk first), ROOT the guest's chosen root or empty. PKGS is the packages, each name or
# name@word, where the release must come from the source whose suite has the word (Debian's backports). KERNEL is the
# kernel GRUB boots now and NIC_DRIVER is same-kernel or newer-kernel: under same-kernel no package of another kernel
# version may be fetched; under newer-kernel a kernel newer than KERNEL must be among them.
# apt works out what to fetch against the guest's own installed packages, so only what the guest lacks is fetched, and
# recommended packages are not. MAX_BYTES caps the download (default 512 MiB), FETCH_SECONDS each apt call (default 1800).
# Ubuntu's and Debian's public mirrors can be slow from a worker (0.15 to 0.35 MB/s measured), so when the guest's sources
# use their public hosts and IBM's own mirror (IBM_MIRROR, default mirrors.adn.networklayer.com) answers a request within
# MIRROR_SECONDS (default 5), the sources are rewritten to it: the same suites, the guest's own keys, so apt still verifies
# every signature. If the mirror does not answer, or any apt step on it fails, the guest's own sources are used instead.
# The download is tried twice; apt resumes a download that timed out from the cache's partial folder, which is kept when
# only the download timed out.
# The output is one line per package fetched, deb <file> <package> <version>, or one line fetch-failed <why>, with the
# cache emptied (except the partial downloads of a download that timed out).
DEVS="${DEVS:-}"
ROOT="${ROOT:-}"
PKGS="${PKGS:-}"
KERNEL="${KERNEL:-}"
NIC_DRIVER="${NIC_DRIVER:-}"
CACHE="${CACHE:-/scratch/v2v-bm-driver}"
a="${APT_DIR:-/run/v2v-bm-fetch}"
MAX_BYTES="${MAX_BYTES:-536870912}"
STATUS_MAX="${STATUS_MAX:-67108864}"
FETCH_SECONDS="${FETCH_SECONDS:-1800}"
# keep_partial is set when only a download timed out.
keep_partial=

cleanup() { rm -r -f "$a"; }
# guestfish -i launches the appliance itself, so a "run" line in its commands is an error; drop it for those calls.
guestfish() {
  case " $* " in *" -i "*) sed '/^run$/d' | command guestfish "$@" ;; *) command guestfish "$@" ;; esac
}
fail() {
  if [ -n "$keep_partial" ]; then
    find "$CACHE" -mindepth 1 -maxdepth 1 ! -name partial -exec rm -r -f {} + 2> /dev/null
  else
    rm -r -f "$CACHE"
  fi
  [ -z "$tried" ] || set -- "$1; IBM's mirror $IBM_MIRROR was tried first and failed ($tried), then the guest's own sources were used"
  echo "fetch-failed $1"
  exit 0
}
# fall_back <why>: while apt reads IBM's mirror, drop it, restore the guest's own sources and run the stage again.
fall_back() {
  tried=$(printf '%s\n' "$1" | cut -c 1-200)
  restore_guest_sources
  stage
  exit 0
}
# fail_apt <why>: fail, adding the last 10 lines apt said on standard output (where it explains an unmet dependency) and
# on standard error (no secret reaches them: the sources carry none), on one line, control characters replaced, each
# cut to its last 512 bytes so the whole is within 1 KiB.
fail_apt() {
  said=
  for f in apt.out apt.err; do
    part=$(tail -n 10 "$a/$f" 2> /dev/null | tr -c '[:print:]\n' ' ' | tr '\n' '|' | tail -c 512)
    [ -z "$part" ] || said="$said $part"
  done
  [ -z "$said" ] || set -- "$1; apt said:$said"
  [ -z "$via" ] || fall_back "$1"
  fail "$1"
}
cleanup
# A partial download of an earlier try is kept: apt resumes it and checks it against the signed hashes.
mkdir -p "$CACHE"
find "$CACHE" -mindepth 1 -maxdepth 1 ! -name partial -exec rm -r -f {} +
mkdir -p "$a" "$CACHE/partial" || fail "could not make the worker's package cache"
trap cleanup EXIT

case "$NIC_DRIVER" in same-kernel | newer-kernel) ;; *) fail "the driver step was given no nicDriver mode" ;; esac
printf '%s\n' "$KERNEL" | grep -Eqx '[A-Za-z0-9._+-]+' || fail "the driver step was given no kernel version"

base64 -d | tar -xzf - -C "$a" --no-same-owner 2>/dev/null
find "$a" -type l -delete
mkdir -p "$a/sources.list.d" "$a/trusted.gpg.d" "$a/keys" "$a/preferences.d" "$a/state/lists/partial" "$a/cache"
[ -f "$a/sources.list" ] || : > "$a/sources.list"
drop_unsafe_source_names
# The filter names each Signed-By key under KEYS_DIR (pkgmirror.KeysDir); the keys are unpacked into this script's own
# folder, so the sources are pointed there.
if [ -n "${KEYS_DIR:-}" ]; then
  printf '%s\n' "$KEYS_DIR" | grep -Eqx '(/[A-Za-z0-9._-]+)+' || fail "unsafe keys folder $KEYS_DIR"
  for f in "$a/sources.list" "$a"/sources.list.d/*; do
    [ -f "$f" ] || continue
    if ! sed "s|$KEYS_DIR/|$a/keys/|g" "$f" > "$f.new" || ! mv "$f.new" "$f"; then fail "could not point the sources at the keys"; fi
  done
fi

# The guest's installed packages, read only, with a size limit.
set --
for d in $DEVS; do set -- "$@" -a "$d"; done
root_cmds() {
  case "$ROOT" in
  "") ;;
  btrfsvol:*)
    r=${ROOT#btrfsvol:}
    echo "mount-vfs ro,subvol=${r#/dev/*/} btrfs ${r%%/[!/]*}"" /"
    ;;
  *) echo "mount-ro $ROOT /" ;;
  esac
}
inspect=-i
[ -n "$ROOT" ] && inspect=
# shellcheck disable=SC2086
size=$(printf 'run\n%s\n-filesize /var/lib/dpkg/status\n' "$(root_cmds)" | LIBGUESTFS_BACKEND=direct guestfish --ro "$@" $inspect 2>/dev/null | tail -n 1)
case "$size" in "" | *[!0-9]*) fail "the guest has no /var/lib/dpkg/status, so the packages it lacks cannot be worked out" ;; esac
[ "$size" -gt 0 ] || fail "the guest's /var/lib/dpkg/status is empty"
[ "$size" -le "$STATUS_MAX" ] || fail "the guest's /var/lib/dpkg/status is larger than $STATUS_MAX bytes"
# shellcheck disable=SC2086
printf 'run\n%s\n-download /var/lib/dpkg/status %s/status\n' "$(root_cmds)" "$a" | LIBGUESTFS_BACKEND=direct guestfish --ro "$@" $inspect > /dev/null 2>&1
[ -s "$a/status" ] || fail "the guest's /var/lib/dpkg/status could not be read"

# IBM's mirror (apt-mirror.sh), when the guest's sources use Ubuntu's or Debian's public hosts and it answers.
mirror_rewrite || via=

stage() {
  set -- -o "Dir::Etc::sourcelist=$a/sources.list" -o "Dir::Etc::sourceparts=$a/sources.list.d" \
    -o "Dir::Etc::trustedparts=$a/trusted.gpg.d" -o Dir::Etc::trusted=/dev/null -o "Dir::State=$a/state" \
    -o Dir::Etc::preferences=/dev/null -o "Dir::Etc::preferencesparts=$a/preferences.d" \
    -o "Dir::Cache=$a/cache" -o "Dir::Cache::archives=$CACHE/" -o "Dir::State::status=$a/status" -o Debug::NoLocking=1 \
    -o APT::Get::AllowUnauthenticated=false -o Acquire::AllowInsecureRepositories=false \
    -o Acquire::AllowDowngradeToInsecureRepositories=false -o Acquire::Check-Valid-Until=true -o Acquire::http::AllowRedirect=false \
    -o APT::Install-Recommends=false -o APT::Install-Suggests=false

  timeout "$FETCH_SECONDS" apt-get "$@" -q update > /dev/null 2> "$a/apt.err" || fail_apt "apt could not read the package lists of the guest's sources"

  # The names, and the release of a name@word package: the suite of the source that offers it and has the word.
  names=
  target=
  for p in $PKGS; do
    name=${p%%@*}
    printf '%s\n' "$name" | grep -Eqx '[a-z0-9][a-z0-9+.-]*' || fail "unsafe package name $name"
    names="$names $name"
    case "$p" in
    *@*)
      word=${p#*@}
      suite=$(apt-cache "$@" policy "$name" 2>/dev/null | awk -v w="$word" '$1 ~ /^[0-9]+$/ && NF >= 4 { s = $3; sub(/\/.*/, "", s); if (index(s, w)) { print s; exit } }')
      [ -n "$suite" ] || fail "no source of the guest whose suite has $word offers $name"
      printf '%s\n' "$suite" | grep -Eqx '[A-Za-z0-9.+-]+' || fail "unsafe suite name for $name"
      target=$suite
      ;;
    esac
  done
  [ -n "$names" ] || fail "the driver step was given no package"
  set -- "$@" -q -y
  [ -n "$target" ] && set -- "$@" -t "$target"

  # A guest whose dpkg status is inconsistent (caught mid-upgrade, a library at a newer version than the packages that need
  # an exact one) makes apt refuse the install. The packages apt would install to repair the status are named with the
  # driver packages, and so is each package apt then says it will not install; the same list is planned and downloaded.
  case_name() { printf '%s\n' "$1" | grep -Eqx '[a-z0-9][a-z0-9+.-]*'; }
  # shellcheck disable=SC2086
  repair=$(timeout "$FETCH_SECONDS" apt-get "$@" -s -f install 2> /dev/null | sed -n -E 's/^Inst ([^ ]+) .*/\1/p')
  for r in $repair; do
    case_name "$r" || fail "unsafe package name $r in the packages apt would install to repair the guest"
    case " $names " in *" $r "*) ;; *) names="$names $r" ;; esac
  done

  # What apt would fetch, with sizes, checked before anything is downloaded.
  # shellcheck disable=SC2086
  if ! timeout "$FETCH_SECONDS" apt-get "$@" --print-uris install $names > "$a/apt.out" 2> "$a/apt.err"; then
    # apt names a package it will not install on standard output: add it, and ask once more.
    added=
    deps=$(sed -n -E 's/.*Depends: ([^ ]+).* but it is not going to be installed.*/\1/p' "$a/apt.out" | sort -u)
    for d in $deps; do
      case_name "$d" || fail "unsafe package name $d in what apt said"
      case " $names " in *" $d "*) ;; *) names="$names $d"; added=1 ;; esac
    done
    [ -n "$added" ] || fail_apt "apt could not work out the packages for$names"
    timeout "$FETCH_SECONDS" apt-get "$@" --print-uris install $names > "$a/apt.out" 2> "$a/apt.err" || fail_apt "apt could not work out the packages for$names"
  fi
  plan=$(cat "$a/apt.out")
  files=$(printf '%s\n' "$plan" | awk '$1 ~ /^'"'"'/ && NF >= 3 { print $2, $3 }')
  [ -n "$files" ] || fail "apt found nothing to add for$names"
  total=0
  newer=
  while read -r f sz; do
    printf '%s\n' "$f" | grep -Eqx '[A-Za-z0-9.+~%_-]+_[A-Za-z0-9.+~%_-]+\.deb' || fail "apt named an unsafe package file $f"
    case "$sz" in "" | *[!0-9]*) fail "apt gave no size for $f" ;; esac
    total=$((total + sz))
    pkg=${f%%_*}
    # A package of a kernel version: the kernel image or its modules.
    v=$(printf '%s\n' "$pkg" | sed -n -E 's/^linux-(image|image-unsigned|modules|modules-extra)-([0-9][A-Za-z0-9.+-]*)$/\2/p')
    if [ -n "$v" ] && [ "$v" != "$KERNEL" ]; then
      if [ "$NIC_DRIVER" = same-kernel ]; then
        fail "the packages would add kernel $v, and nicDriver same-kernel keeps the guest on $KERNEL"
      fi
      if [ "$(printf '%s\n%s\n' "$KERNEL" "$v" | sort -V | tail -n 1)" = "$v" ]; then newer=$v; fi
    fi
  done << EOF
$files
EOF
  [ "$total" -le "$MAX_BYTES" ] || fail "the packages are $total bytes, over the limit of $MAX_BYTES"
  if [ "$NIC_DRIVER" = newer-kernel ] && [ -z "$newer" ]; then
    fail "the packages hold no kernel newer than $KERNEL"
  fi

  # The download is tried twice. A try that timed out leaves what it fetched in the cache's partial folder, and the second
  # try (and a later step) resumes from it, so a slow mirror that moves part of a file each time still gets there.
  download() {
    # shellcheck disable=SC2086
    timeout "$FETCH_SECONDS" apt-get "$@" --download-only install $names > "$a/apt.out" 2> "$a/apt.err"
  }
  download "$@" || download "$@"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    if [ "$rc" -eq 124 ]; then
      : > "$a/apt.err"
      keep_partial=1
      [ -z "$via" ] || fall_back "apt could not download the packages: timed out after $FETCH_SECONDS seconds, twice"
      fail "apt could not download the packages: timed out after $FETCH_SECONDS seconds, twice; the partly downloaded files are kept for the next try"
    fi
    fail_apt "apt could not download the packages"
  fi
  rm -r -f "$CACHE/partial" "$CACHE/lock"
  # The cache must hold exactly what apt listed, within the limit.
  want=$(printf '%s\n' "$files" | awk '{print $1}' | sort)
  have=$(cd "$CACHE" && find . -mindepth 1 -maxdepth 1 | sed 's#^\./##' | sort)
  if [ "$want" != "$have" ]; then
    [ -z "$via" ] || fall_back "the downloaded packages are not the ones apt listed"
    fail "the downloaded packages are not the ones apt listed"
  fi
  [ "$(cat "$CACHE"/*.deb | wc -c)" -le "$MAX_BYTES" ] || fail "the downloaded packages are over the limit of $MAX_BYTES bytes"
  for f in $want; do
    rest=${f#*_}
    echo "deb $f ${f%%_*} $(printf '%s\n' "${rest%_*}" | sed 's/%3a/:/g')"
  done
  exit 0
}
stage
