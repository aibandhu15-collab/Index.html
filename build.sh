#!/bin/sh
# Builds dist/LaptopUnlock.exe and dist/LaptopUnlock.apk on Linux.
# Needs: Go, g++-mingw-w64-x86-64-posix, JDK 17+, Gradle 8.11+, ANDROID_HOME with platform 35.
set -e
cd "$(dirname "$0")"
mkdir -p dist
CXX=x86_64-w64-mingw32-g++-posix
(cd laptop/credprovider && $CXX -std=c++17 -O2 -Wall -Wextra -shared -static -s \
    -o LaptopUnlockProvider.dll provider.cpp provider.def -lole32 -lsecur32 -lshlwapi -luuid)
(cd laptop && go test ./core && GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o ../dist/LaptopUnlock.exe . \
    && go build -o ../dist/devserver ./cmd/devserver)
(cd android && DEVSERVER="$PWD/../dist/devserver" gradle $GRADLE_ARGS --console=plain testDebugUnitTest assembleDebug)
cp android/app/build/outputs/apk/debug/app-debug.apk dist/LaptopUnlock.apk
ls -l dist
