#!/bin/sh
# Copies files shared between the cloud platform and the edge before building the edge.
set -e
cd "$(dirname "$0")/.."
rm -rf edge/cmd/vigil-edge/builtin && mkdir -p edge/cmd/vigil-edge/builtin && cp -r drivers/* edge/cmd/vigil-edge/builtin/
cp platform/web/devices.js platform/web/icon.svg edge/internal/localui/

cp contracts/device-db.json edge/internal/discovery/device-db.json
# The cloud classifies scan results from controller agents with the same database.
cp contracts/device-db.json platform/src/device-db.json
cp edge/internal/discovery/oui.txt.gz edge/internal/discovery/OUI-NOTICE.txt platform/src/
echo "shared files synced"
