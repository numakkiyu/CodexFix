#!/bin/sh
set -eu
[ "$(id -u)" -eq 0 ] || { echo "Run with sudo" >&2; exit 1; }
name=com.local.codexfix
plist="/Library/LaunchDaemons/$name.plist"
dir="/Library/Application Support/CodexFix"
bin="$dir/CodexFix"
if [ "${1:-}" = "--uninstall" ]; then
  [ -f "$plist" ] || exit 0
  [ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$plist")" = "$bin" ] || exit 1
  launchctl bootout "system/$name" || exit 1
  unlink "$plist"
  echo "Service removed. Binary and settings retained."
  exit 0
fi
if [ "${1:-}" = "--upgrade" ]; then
  [ -f "$plist" ] || { echo "Daemon is not installed" >&2; exit 1; }
  [ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$plist")" = "$bin" ] || exit 1
  [ ! -L "$dir" ] && [ ! -L "$bin" ] || exit 1
  [ "$(stat -f '%u' "$dir")" = 0 ] || exit 1
  src="$(cd "$(dirname "$0")" && pwd)/CodexFix"
  launchctl bootout "system/$name" || true
  if [ -f "$bin" ]; then cp -p "$bin" "$bin.bak"; fi
  install -o root -g wheel -m 755 "$src" "$bin"
  if ! launchctl bootstrap system "$plist"; then
    if [ -f "$bin.bak" ]; then mv "$bin.bak" "$bin"; launchctl bootstrap system "$plist" || true; fi
    exit 1
  fi
  echo "CodexFix upgraded. Codex configuration is unchanged."
  exit 0
fi
[ ! -e "$plist" ] && [ ! -L "$plist" ] || { echo "Daemon already exists" >&2; exit 1; }
[ ! -L "$dir" ] && [ ! -L "$bin" ] || exit 1
if [ -e "$dir" ]; then [ "$(stat -f '%u' "$dir")" = 0 ] || exit 1; fi
for port in 17861 17862; do
 if /usr/sbin/lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null; then echo "Port $port in use" >&2; exit 1; fi
done
src="$(cd "$(dirname "$0")" && pwd)/CodexFix"
install -d -o root -g wheel -m 755 "$dir"
install -o root -g wheel -m 755 "$src" "$bin"
umask 022
cat > "$plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>$name</string>
<key>ProgramArguments</key><array><string>$bin</string><string>service</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ProcessType</key><string>Standard</string>
<key>ThrottleInterval</key><integer>3</integer>
</dict></plist>
EOF
chown root:wheel "$plist"
chmod 644 "$plist"
plutil -lint "$plist"
launchctl bootstrap system "$plist"
echo "CodexFix installed. Codex configuration is unchanged."

