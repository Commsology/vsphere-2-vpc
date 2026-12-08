#!/bin/bash
# New for v2vd. v2v-ready.sh <env file> exits 0 only when v2vd can start: IC_API_KEY is set; when GOVC_URL is set, so
# are GOVC_USERNAME and GOVC_PASSWORD; when VBR_URL is set, so are VBR_USERNAME and VBR_PASSWORD; when HYPERV_URL is set, so are HYPERV_USERNAME and HYPERV_PASSWORD; when OCPV_API_URL is set, so is OCPV_TOKEN; when CLASSIC_ALLOW_RESCUE or CLASSIC_API_KEY is set, so is CLASSIC_API_KEY.
# When the env file names a sources file (V2V_SOURCES_FILE), that file can be read and each source in it has its login:
# V2V_SRC_<NAME>_USERNAME and _PASSWORD for a vcenter, vbr or hyperv source, V2V_SRC_<NAME>_TOKEN for an ocpv or classic source
# (the name in upper case, hyphens as underscores). v2vd refuses to start with a source and no login for it, and systemd
# would then restart it for ever. Prints the names that are missing, never a value.
# v2v-ready.sh --list <env file> prints each source of that sources file as "name kind", one a line, and nothing when the
# env file names none; v2v-set-credentials uses it, so the file is read in one place.
set -euo pipefail
list=false
if [ "${1:-}" = --list ]; then
  list=true
  shift
fi
envfile=${1:?usage: v2v-ready.sh [--list] <env file>}

# set_in NAME: true when the file has NAME with a non-empty value, quoted or not.
set_in() { grep -qE "^$1=(\"..*\"|[^\"].*)\$" "$envfile"; }

# value_of NAME: the last value of NAME in the file, without its double or single quotes.
value_of() {
  local v
  v=$(sed -n "s/^$1=//p" "$envfile" | tail -n 1)
  case "$v" in
    \"*\") v=${v#\"}; v=${v%\"} ;;
    \'*\') v=${v#\'}; v=${v%\'} ;;
  esac
  printf '%s' "$v"
}

# sources_of FILE: "name kind" for each entry of a sources file, with the python3 the control VSI has and no YAML
# library: an entry is a block ("- name: x" and its keys below, in any order) or one line ("- {name: x, kind: vbr}"), a
# block scalar's lines (caPem: |) are skipped, and a file that is JSON is read as JSON.
sources_of() {
  python3 - "$1" <<'PY'
import json, sys

path = sys.argv[1]
try:
    text = open(path).read()
except OSError as e:
    sys.exit("the sources file %s cannot be read (%s)" % (path, e.strerror))

def scalar(v):
    v = v.strip()
    if len(v) >= 2 and v[0] in "\"'" and v[-1] == v[0]:
        return v[1:-1]
    return v.split(" #")[0].strip()

entries = []
if text.lstrip().startswith("{"):
    try:
        entries = [e for e in json.loads(text).get("sources", []) if isinstance(e, dict)]
    except (ValueError, AttributeError):
        entries = []
else:
    cur, item_col, block_col = None, -1, None
    for line in text.splitlines():
        body = line.strip()
        if not body or body.startswith("#"):
            continue
        indent = len(line) - len(line.lstrip())
        if block_col is not None:
            if indent > block_col:
                continue
            block_col = None
        if body == "-" or body.startswith("- "):
            cur, item_col = {}, indent
            entries.append(cur)
            body = body[1:].strip()
            if body.startswith("{") and body.endswith("}"):
                for part in body[1:-1].split(","):
                    k, _, v = part.partition(":")
                    cur[scalar(k)] = scalar(v)
                continue
            if not body:
                continue
        elif cur is None or indent <= item_col:
            cur = None
            continue
        key_col = len(line) - len(body)
        k, sep, v = body.partition(":")
        if not sep:
            continue
        if v.strip()[:1] in ("|", ">"):
            block_col = key_col
            continue
        cur[scalar(k)] = scalar(v)

for e in entries:
    name = str(e.get("name", "")).strip()
    if name:
        print(name, str(e.get("kind", "")).strip())
PY
}

file=$(value_of V2V_SOURCES_FILE)
srcs=""
if [ -n "$file" ]; then
  if ! srcs=$(sources_of "$file"); then
    $list && exit 1
    echo "v2vd is not ready; fix or remove V2V_SOURCES_FILE in $envfile"
    exit 1
  fi
fi
if $list; then
  [ -z "$srcs" ] || printf '%s\n' "$srcs"
  exit 0
fi

missing=""
need() { set_in "$1" || missing="$missing $1"; }
need IC_API_KEY
if set_in GOVC_URL; then need GOVC_USERNAME; need GOVC_PASSWORD; fi
if set_in VBR_URL; then need VBR_USERNAME; need VBR_PASSWORD; fi
if set_in HYPERV_URL; then need HYPERV_USERNAME; need HYPERV_PASSWORD; fi
if set_in OCPV_API_URL; then need OCPV_TOKEN; fi
if set_in CLASSIC_ALLOW_RESCUE || set_in CLASSIC_API_KEY; then need CLASSIC_API_KEY; fi
while read -r name kind; do
  [ -n "$name" ] || continue
  var=V2V_SRC_$(printf '%s' "$name" | tr 'a-z-' 'A-Z_')
  case "$kind" in
    ocpv | classic) need "${var}_TOKEN" ;;
    *) need "${var}_USERNAME"; need "${var}_PASSWORD" ;;
  esac
done <<< "$srcs"
if [ -n "$missing" ]; then
  echo "v2vd is not ready; still to set:$missing"
  exit 1
fi
