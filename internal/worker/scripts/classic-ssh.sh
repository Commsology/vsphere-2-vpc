# Shared by the classic-*.sh worker scripts, which the control side runs after bm-ssh.sh and this text. It replaces on_server
# for a Classic server in its rescue system (spec 5.2): the login is root, so there is no sudo, and every command first
# checks that the server's memory holds this move's marker (MARKER, written by the control side's one login). A server that
# restarted into its own system has no marker, so nothing is read from it or started on it. The marker is not a secret.
on_server() {
	local kv hdr=""
	[ -n "${MARKER:-}" ] || {
		echo "classic-ssh: no marker was given" >&2
		return 1
	}
	for kv in "AGENT_DIR=$srv_agent" "RUN_DIR=$srv_run" "$@"; do
		hdr+="${kv%%=*}=$(printf '%q' "${kv#*=}")"$'\n'
	done
	{
		printf '%s' "$hdr"
		printf '%s\n' "[ \"\$(cat /run/v2v-rescue-marker 2>/dev/null)\" = $(printf '%q' "$MARKER") ] || { echo 'the server is not in the rescue system of this move: its marker is missing' >&2; exit 1; }"
		cat
	} | ssh "${sshopts[@]}" "$LOGIN@$SERVER" 'bash -s'
}
