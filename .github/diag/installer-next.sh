#!/usr/bin/env bash
# Fork-only diagnostic for #165: runs each tree's real install.sh with fixture
# downloads, then runs the exact Next command it printed with /bin/sh, and
# checks which binary that started and with what arguments.
#
# usage: installer-next.sh <base tree> <patch tree> <work dir>
#
# The release is a fixture: a stand-in agentbus that prints its identity, its
# $0 and its arguments, in a tar.gz with its checksums.txt. A curl shim serves
# those two files by name for the one release URL, and fails any other. An
# older stand-in sits in its own folder. The install folder holds a space and
# an apostrophe. The Next command runs with the case's PATH; the installer
# with the shim's folder before it, which holds curl only.
set -euo pipefail

base_tree=$(cd "$1" && pwd -P)
patch_tree=$(cd "$2" && pwd -P)
work=$3
rm -rf "$work"
mkdir -p "$work"
work=$(cd "$work" && pwd -P)

case $(uname -s) in Darwin) os=darwin ;; Linux) os=linux ;; *) exit 1 ;; esac
case $(uname -m) in x86_64 | amd64) arch=amd64 ;; arm64 | aarch64) arch=arm64 ;; *) exit 1 ;; esac
version=9.9.9
sys=/usr/bin:/bin:/usr/sbin:/sbin
fix=$work/fixture shim=$work/shim old=$work/old home=$work/home elsewhere=$work/elsewhere
dest_parent="$work/it's a dir"
dest="$dest_parent/bin"
mkdir -p "$fix/pkg" "$shim" "$old" "$home" "$elsewhere"

# stand_in <id> <file>
stand_in() {
  cat > "$2" <<EOF
#!/bin/sh
printf 'id=$1\n'
printf 'self=%s\n' "\$0"
for a in "\$@"; do printf 'arg=[%s]\n' "\$a"; done
EOF
  chmod 755 "$2"
}
stand_in new "$fix/pkg/agentbus"
stand_in old "$old/agentbus"
archive="agentbus_${version}_${os}_${arch}.tar.gz"
tar -czf "$fix/$archive" -C "$fix/pkg" agentbus
if command -v sha256sum > /dev/null 2>&1; then
  (cd "$fix" && sha256sum "$archive" > checksums.txt)
else
  (cd "$fix" && shasum -a 256 "$archive" > checksums.txt)
fi

cat > "$shim/curl" <<'EOF'
#!/bin/sh
# Fixture curl: the release's two files from $FIXTURE, by name, and nothing else.
out= url=
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
case $url in
  https://github.com/staysup/agentbus/releases/download/v9.9.9/*) ;;
  *) echo "fixture curl: unexpected URL $url" >&2; exit 22 ;;
esac
[ -n "$out" ] || { echo "fixture curl: no -o" >&2; exit 2; }
cp "$FIXTURE/${url##*/}" "$out"
EOF
chmod 755 "$shim/curl"

[ "$(env -i PATH="$shim:$sys" /bin/sh -c 'command -v curl')" = "$shim/curl" ] || {
  echo "the installer would not use the fixture curl" >&2
  exit 1
}
if env -i PATH="$sys" /bin/sh -c 'command -v agentbus' > /dev/null 2>&1; then
  echo "an agentbus is already on the system PATH; the cases would not mean what they say" >&2
  exit 1
fi
echo "/bin/sh: $(ls -l /bin/sh)"
echo "install folder: $dest"

fails=0
bad() { echo "  MISMATCH: $*"; fails=$((fails + 1)); }

# run_case <tree label> <tree> <case> <PATH> <install dir> <install cwd>
# Installs into a fresh folder with the shim's folder and then that PATH,
# then runs the printed Next command with /bin/sh, that PATH, from another
# folder. Sets got_rc,
# got_id, got_self, got_args and next.
run_case() {
  label=$1 tree=$2 c=$3 path=$4 idir=$5 icwd=$6
  got_rc= got_id= got_self= got_args= next=
  rm -rf "$dest_parent" "$work/rel"
  mkdir -p "$work/rel"
  inst=$work/$label.$c.install.txt run=$work/$label.$c.run.txt
  if ! (cd "$icwd" && env -i HOME="$home" PATH="$shim:$path" SHELL=/bin/sh FIXTURE="$fix" \
    AGENTBUS_INSTALL_DIR="$idir" AGENTBUS_VERSION=$version AGENTBUS_WALL=no \
    /bin/sh "$tree/install.sh") > "$inst" 2>&1; then
    echo "  install failed:"; sed 's/^/    /' "$inst"; fails=$((fails + 1)); return 0
  fi
  [ "$(grep -c '^Next: ' "$inst")" = 1 ] || { bad "$label case $c: not exactly one Next line"; return 0; }
  next=$(sed -n 's/^Next: //p' "$inst")
  set +e
  (cd "$elsewhere" && env -i HOME="$home" PATH="$path" /bin/sh -c "$next") > "$run" 2>&1
  got_rc=$?
  set -e
  got_id=$(sed -n 's/^id=//p' "$run")
  got_self=$(sed -n 's/^self=//p' "$run")
  got_args=$(sed -n 's/^arg=//p' "$run" | tr '\n' ' ')
  printf '%-5s case %s  rc=%-3s id=%-4s args=%-14s Next: %s\n' "$label" "$c" "$got_rc" "${got_id:-none}" "${got_args:-none}" "$next"
  [ "$got_rc" = 0 ] || sed 's/^/    | /' "$run"
}

# expect <label> <case> <rc> <id or none> [path the binary must report]
expect() {
  [ "$got_rc" = "$3" ] || bad "$1 case $2: exit $got_rc, want $3"
  [ "${got_id:-none}" = "$4" ] || bad "$1 case $2: started ${got_id:-none}, want $4"
  if [ "$4" != none ]; then
    [ "$got_args" = "[up] [-open] " ] || bad "$1 case $2: arguments $got_args, want [up] [-open]"
  fi
  if [ -n "${5:-}" ]; then
    [ "$got_self" = "$5" ] || bad "$1 case $2: the binary ran as $got_self, want $5"
  fi
}

# note_says <file> <yes|no>: the PATH note for the install folder is there or not.
note_says() {
  if grep -qF "Note: $dest is not on your PATH." "$1"; then has=yes; else has=no; fi
  [ "$has" = "$2" ] || bad "$1: PATH note $has, want $2"
}

paths=(
  ""
  "$sys"
  "$old:$sys"
  "$old:$dest:$sys"
  "$dest:$old:$sys"
)
descs=(
  ""
  "install folder absent from PATH, no older binary"
  "install folder absent from PATH, an older binary available"
  "install folder on PATH, an older binary first"
  "install folder first on PATH"
)
base_want=("" "127 none" "0 old" "0 old" "0 new")
notes=("" yes yes no no)

for c in 1 2 3 4; do
  echo "== case $c: ${descs[$c]}"
  echo "   PATH=${paths[$c]}"
  run_case base "$base_tree" $c "${paths[$c]}" "$dest" "$work"
  read -r rc id <<< "${base_want[$c]}"
  expect base $c "$rc" "$id"
  note_says "$work/base.$c.install.txt" "${notes[$c]}"
  run_case patch "$patch_tree" $c "${paths[$c]}" "$dest" "$work"
  installed="$(cd "$dest" 2>/dev/null && pwd -P)/agentbus" || installed="(not installed)"
  expect patch $c 0 new "$installed"
  note_says "$work/patch.$c.install.txt" "${notes[$c]}"
  # The two trees print the same lines but the Next one.
  if ! diff <(grep -v '^Next: ' "$work/base.$c.install.txt") <(grep -v '^Next: ' "$work/patch.$c.install.txt") > "$work/diff.$c.txt"; then
    bad "case $c: base and patch print more than the Next line differently"; sed 's/^/    /' "$work/diff.$c.txt"
  fi
done

# Extra: a relative AGENTBUS_INSTALL_DIR, run from another folder; the
# patch's cd -P makes the printed path absolute.
echo "== extra: relative install folder \"it's rel/bin\", off PATH, Next run from another folder"
run_case base "$base_tree" rel "$sys" "it's rel/bin" "$work/rel"
expect base rel 127 none
run_case patch "$patch_tree" rel "$sys" "it's rel/bin" "$work/rel"
expect patch rel 0 new "$work/rel/it's rel/bin/agentbus"

echo
echo "== base install output, case 1"
sed 's/^/  /' "$work/base.1.install.txt"
echo "== patch install output, case 1"
sed 's/^/  /' "$work/patch.1.install.txt"
echo
if [ "$fails" -ne 0 ]; then
  echo "$fails mismatches"
  exit 1
fi
echo "all cases as expected: base reproduces #165 (127, old, old, new); the patch starts the new binary with up -open in each"
