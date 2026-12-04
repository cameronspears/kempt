#!/bin/sh
# Installs weft: downloads the program for this machine into ~/.local/bin, then turns it on.
# Usage: curl -fsSL https://raw.githubusercontent.com/cameronspears/weft/main/install.sh | sh
set -eu
os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
dir="$HOME/.local/bin"; mkdir -p "$dir"
curl -fsSL "https://github.com/cameronspears/weft/releases/latest/download/weft-$os-$arch" -o "$dir/weft.new"
chmod +x "$dir/weft.new"
[ ! -x "$dir/weft" ] || cp "$dir/weft" "$dir/weft.prev" # kept so `weft rollback` can go back to it
mv "$dir/weft.new" "$dir/weft"
"$dir/weft" install
case ":$PATH:" in *":$dir:"*) ;; *) echo "Add $dir to your PATH to run weft by name." ;; esac
