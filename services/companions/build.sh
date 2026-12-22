#!/usr/bin/env bash
# Build the arm64 programs with the Android NDK (r27). Usage: ANDROID_NDK=<path> ./build.sh
set -euo pipefail
cd "$(dirname "$0")"
bin=$(echo "${ANDROID_NDK:?set ANDROID_NDK}"/toolchains/llvm/prebuilt/*/bin)
out=${OUT:-prebuilt}; tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT; mkdir -p "$out"
cc="$bin/aarch64-linux-android34-clang"; common=(-O2 -Indk -ffile-prefix-map="$PWD"=. -Wl,--build-id=none -s)
cm=configuration-manager
"$cc" -O2 -c $cm/cJSON.c -o "$tmp/cJSON.o"
"$cc++" "${common[@]}" -std=c++17 -Wall -Werror -static-libstdc++ -I$cm \
  $cm/tesla-android-configuration-manager.cpp "$tmp/cJSON.o" -o "$out/tesla-android-configuration-manager"
ts=virtual-touchscreen
"$cc" "${common[@]}" -std=gnu99 -Wall -I$ts/libws $ts/tesla-android-virtual-touchscreen.c $ts/libws/*.c \
  -o "$out/tesla-android-virtual-touchscreen"
