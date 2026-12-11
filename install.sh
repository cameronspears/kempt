#!/bin/sh
# Installs kempt: downloads the program for this machine into ~/.local/bin, then turns it on.
# Usage: curl -fsSL https://raw.githubusercontent.com/cameronspears/kempt/main/install.sh | sh
set -eu
os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
dir="$HOME/.local/bin"; mkdir -p "$dir"
curl -fsSL "https://github.com/cameronspears/kempt/releases/latest/download/kempt-$os-$arch" -o "$dir/kempt.new"
chmod +x "$dir/kempt.new"
[ ! -x "$dir/kempt" ] || cp "$dir/kempt" "$dir/kempt.prev" # kept so `kempt rollback` can go back to it
mv "$dir/kempt.new" "$dir/kempt"
"$dir/kempt" install
case ":$PATH:" in *":$dir:"*) ;; *) echo "Add $dir to your PATH to run kempt by name." ;; esac
