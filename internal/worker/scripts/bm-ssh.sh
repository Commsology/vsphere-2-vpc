set -euo pipefail
# Shared by the bm-*.sh worker scripts, which the control side runs after this text: the SSH settings for reaching the
# bare metal server (spec 3.1, D118). SERVER and LOGIN are the server's address and login user. The key and the
# server's host key live in a memory-backed folder (bm-key.sh). Strict host key checking: bm-start.sh learns the key
# at the first connection to a new server, and every later connection must present the same one. V2V_BM_DIR,
# V2V_BM_HEAD_DIR, SYS_BLOCK, DEV_DIR, SRV_AGENT_DIR and SRV_RUN_DIR are for tests.
dir=${V2V_BM_DIR:-/run/v2v-bm}
headdir=${V2V_BM_HEAD_DIR:-/var/lib/v2v-bm}
head=$headdir/head-0.img
sysblock=${SYS_BLOCK:-/sys/block}
devdir=${DEV_DIR:-/dev}
# Not under /run: IBM's Ubuntu 24.04 image mounts /run noexec (#407).
srv_agent=${SRV_AGENT_DIR:-/var/lib/v2v-agent}
srv_run=${SRV_RUN_DIR:-/run}
sshopts=(-i "$dir/id" -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile="$dir/known_hosts"
	-o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o ConnectTimeout=20
	-o ServerAliveInterval=15 -o ServerAliveCountMax=4 -o Compression=no)
# on_server runs its standard input as a bash script, as root through sudo -n, on the server. Each argument is a
# NAME=value the script gets, after AGENT_DIR (the agent's root-only folder) and RUN_DIR.
on_server() {
	local kv hdr=""
	for kv in "AGENT_DIR=$srv_agent" "RUN_DIR=$srv_run" "$@"; do
		hdr+="${kv%%=*}=$(printf '%q' "${kv#*=}")"$'\n'
	done
	{
		printf '%s' "$hdr"
		cat
	} | ssh "${sshopts[@]}" "$LOGIN@$SERVER" 'sudo -n bash -s'
}

# put_agent puts the copy agent ($dir/v2v-agent) in the agent's root-only folder on the server.
put_agent() {
	local script q
	q=$(printf '%q' "$srv_agent")
	script="umask 077; mkdir -p $q && chmod 0700 $q && o=\$(findmnt -no OPTIONS --target $q) && case ,\$o, in *,noexec,*) echo 'bm-ssh: the copy agent folder $srv_agent is mounted noexec on the server, so the agent cannot run there' >&2; exit 1;; esac && cat >$q/v2v-agent.new && chmod 0700 $q/v2v-agent.new && mv -f $q/v2v-agent.new $q/v2v-agent"
	ssh "${sshopts[@]}" "$LOGIN@$SERVER" "sudo -n sh -c $(printf '%q' "$script")" <"$dir/v2v-agent"
}
