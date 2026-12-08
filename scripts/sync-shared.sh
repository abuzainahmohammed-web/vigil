#!/bin/sh
# Copies files shared between the cloud platform and the edge before building the edge.
set -e
cd "$(dirname "$0")/.."
rm -rf edge/cmd/vigil-edge/builtin && mkdir -p edge/cmd/vigil-edge/builtin && cp -r drivers/* edge/cmd/vigil-edge/builtin/
cp platform/web/devices.js platform/web/icon.svg edge/internal/localui/
echo "shared files synced"
