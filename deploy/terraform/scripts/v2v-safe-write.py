#!/usr/bin/env python3
# Writes v2vd's env file, and the sources file, as root, so the v2vd service user cannot redirect the write:
#   v2v-safe-write set <file> <group> <NAME>                 sets NAME to the value in V2V_VALUE, quoted, keeping every other line
#   v2v-safe-write keep <file> <group> <settings> [<earlier>] writes the settings, then the credential lines of <file> as it is,
#                                                             or, when there is none, of <earlier> (an env file of an older layout)
#   v2v-safe-write copy <file> <group> <mode> <source>       writes a copy of <source>
#   v2v-safe-write prune <file> <group> <STEM>...            removes V2V_SRC_<STEM>_USERNAME, _PASSWORD and _TOKEN, and nothing else
# The folder of <file> must be reached with no link on the way, be owned by root and be writable by no one else, so the
# v2vd user cannot put a file or a link in it. A <file> that is there already must be a plain file owned by root, not a
# link. The new file is made beside it under a new name (O_CREAT|O_EXCL|O_NOFOLLOW), given owner root, the group and mode
# 0640 (or <mode>) explicitly, never copied from the old file, and then renamed over it. Nothing secret is printed.
# V2V_ROOT_UID exists for tests, which do not run as root.
import os
import re
import secrets
import stat
import sys

ROOT = int(os.environ.get("V2V_ROOT_UID", "0"))
CREDENTIALS = re.compile(r"^(IC_API_KEY|GOVC_USERNAME|GOVC_PASSWORD|VBR_USERNAME|VBR_PASSWORD|HYPERV_USERNAME|HYPERV_PASSWORD|OCPV_TOKEN|CLASSIC_API_KEY|V2V_SRC_[A-Z0-9_]+_(USERNAME|PASSWORD|TOKEN))=")


def refuse(msg):
    sys.stderr.write("v2v-safe-write: " + msg + "; nothing changed\n")
    sys.exit(1)


def open_dir(path):
    """Opens the folder of path, one part at a time with no link followed, and checks that only root can write it."""
    if not path.startswith("/"):
        refuse(path + " is not an absolute path")
    fd = os.open("/", os.O_RDONLY | os.O_DIRECTORY)
    for part in [p for p in path.split("/") if p]:
        try:
            nxt = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
        except OSError:
            os.close(fd)
            refuse(path + " has a link or a missing folder on its way")
        os.close(fd)
        fd = nxt
    st = os.fstat(fd)
    if st.st_uid != ROOT or st.st_mode & 0o022:
        os.close(fd)
        refuse("the folder " + path + " must be owned by root and writable by no one else")
    return fd


def check_existing(dfd, name, where):
    """Says whether name is there in dfd; refuses a link, or anything but a plain file owned by root."""
    try:
        st = os.stat(name, dir_fd=dfd, follow_symlinks=False)
    except FileNotFoundError:
        return False
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode) or st.st_uid != ROOT:
        refuse(where + " is a link, or not a plain file owned by root")
    return True


def read_in(dfd, name):
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=dfd)
    with os.fdopen(fd) as f:
        return f.read()


def read_earlier(path):
    """Reads an env file of an older layout, whose folder may be the v2vd user's: never through a link, root's only."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    except FileNotFoundError:
        return ""
    except OSError:
        refuse(path + " is a link")
    st = os.fstat(fd)
    if not stat.S_ISREG(st.st_mode) or st.st_uid != ROOT:
        os.close(fd)
        refuse(path + " is not a plain file owned by root")
    with os.fdopen(fd) as f:
        return f.read()


def gid_of(group):
    import grp
    try:
        return grp.getgrnam(group).gr_gid
    except KeyError:
        refuse("there is no group " + group)


def replace(dfd, name, text, gid, mode):
    tmp = "." + name + "." + secrets.token_hex(6)
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=dfd)
    try:
        os.fchown(fd, ROOT, gid)
        os.fchmod(fd, mode)
        with os.fdopen(fd, "w") as f:
            f.write(text)
            f.flush()
            os.fsync(f.fileno())
        os.rename(tmp, name, src_dir_fd=dfd, dst_dir_fd=dfd)
    except BaseException:
        try:
            os.unlink(tmp, dir_fd=dfd)
        except OSError:
            pass
        raise


def main(argv):
    if len(argv) < 4:
        refuse("usage: v2v-safe-write set|keep|copy|prune <file> <group> ...")
    cmd, path, group = argv[1], argv[2], argv[3]
    folder, name = os.path.split(path)
    dfd = open_dir(folder)
    there = check_existing(dfd, name, path)
    gid = gid_of(group)
    if cmd == "set" and len(argv) == 5:
        var = argv[4]
        old = read_in(dfd, name).splitlines() if there else []
        value = os.environ["V2V_VALUE"].replace("\\", "\\\\").replace('"', '\\"')
        lines = [l for l in old if not l.startswith(var + "=")] + ['%s="%s"' % (var, value)]
        replace(dfd, name, "\n".join(lines) + "\n", gid, 0o640)
    elif cmd == "keep" and len(argv) in (5, 6):
        with open(argv[4]) as f:
            text = f.read()
        if text and not text.endswith("\n"):
            text += "\n"
        source = read_in(dfd, name) if there else (read_earlier(argv[5]) if len(argv) == 6 else "")
        text += "".join(l + "\n" for l in source.splitlines() if CREDENTIALS.match(l))
        replace(dfd, name, text, gid, 0o640)
    elif cmd == "prune" and len(argv) >= 5:
        stems = argv[4:]
        if not there or any(not re.fullmatch(r"[A-Z0-9_]+", st) for st in stems):
            refuse("prune needs an existing file and names in upper case letters, digits and underscores")
        gone = re.compile(r"^V2V_SRC_(%s)_(USERNAME|PASSWORD|TOKEN)=" % "|".join(stems))
        kept = [l for l in read_in(dfd, name).splitlines() if not gone.match(l)]
        replace(dfd, name, "\n".join(kept) + "\n", gid, 0o640)
    elif cmd == "copy" and len(argv) == 6:
        with open(argv[5]) as f:
            text = f.read()
        replace(dfd, name, text, gid, int(argv[4], 8))
    else:
        refuse("usage: v2v-safe-write set|keep|copy|prune <file> <group> ...")


if __name__ == "__main__":
    main(sys.argv)
