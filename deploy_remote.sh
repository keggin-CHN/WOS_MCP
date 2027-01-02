#!/bin/bash
set -euo pipefail

# Build Go application first — never kill the running server if build fails
echo "Building Go application..."
(
    cd wos_mcp_go
    go mod tidy
    go build -o ../wos_mcp
)

# Set port to 7861 and listen_public=true while preserving 0600 permissions
if [ -f "config.json" ]; then
    if command -v jq >/dev/null 2>&1; then
        umask 077
        jq '.port = 7861 | .listen_public = true' config.json > config.json.tmp && mv config.json.tmp config.json
        chmod 600 config.json
    else
        sed -i 's/"port": *[0-9]*/"port": 7861/' config.json
        sed -i 's/"listen_public": *false/"listen_public": true/' config.json
        chmod 600 config.json
    fi
fi

# Stop any existing instance of this server (no sudo needed for user-owned process)
if [ -f "mcp_server.pid" ]; then
    OLD_PID=$(cat mcp_server.pid 2>/dev/null || true)
    if [ -n "$OLD_PID" ] && kill -0 "$OLD_PID" 2>/dev/null; then
        echo "Stopping existing server (PID $OLD_PID)..."
        kill "$OLD_PID"
        sleep 1
    fi
    rm -f mcp_server.pid
fi

# If the port is still occupied by a previous orphan process, try to free it (best effort, no sudo)
if command -v fuser >/dev/null 2>&1; then
    fuser -k 7861/tcp 2>/dev/null || true
fi

# Run in headless server mode (required on servers without desktop GUI)
echo "Starting headless server in background..."
if [ -z "${WOS_API_TOKEN:-}" ]; then
    echo "WARNING: WOS_API_TOKEN is not set while listen_public=true; set WOS_API_TOKEN or config.json api_token before exposing to untrusted networks."
fi
nohup ./wos_mcp --headless > server.log 2>&1 &
NEW_PID=$!
echo "$NEW_PID" > mcp_server.pid
sleep 1
if ! kill -0 "$NEW_PID" 2>/dev/null; then
    echo "ERROR: Server exited immediately; check server.log"
    exit 1
fi
echo "Server started successfully on port 7861! (PID $NEW_PID)"
echo "Logs: server.log  |  Stop: kill \$(cat mcp_server.pid)"
