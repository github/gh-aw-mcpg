#!/usr/bin/env python3
"""Inject a local Docker build step into a smoke test lock file.

Called by scripts/patch-smoke-local-build.sh — not intended for direct use.
Exits 0 on success, 1 if no insertion point was found.
"""
import re
import sys

LOCAL_IMAGE = "awmg-smoke-local:latest"
IMAGE = re.compile(r"ghcr\.io/github/gh-aw-mcpg:latest@sha256:[0-9a-f]{64}")

BUILD_STEP = """\
      - name: Build MCP Gateway from source (local)
        env:
          BUILD_VERSION: ${{ github.sha }}
        run: |
          # Install Rust with WASM target for the guard
          curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y --default-toolchain stable -t wasm32-wasip1
          source "$HOME/.cargo/env"
          # Build WASM guard
          make -C guards/github-guard build
          # Build the image used by this job's gateway consumers
          docker build -t awmg-smoke-local:latest \\
            --build-arg VERSION="$BUILD_VERSION" .
          echo "Built local gateway image from $(git rev-parse --short HEAD)"
"""

lockfile = sys.argv[1]

with open(lockfile, "r") as f:
    lines = f.readlines()

result = []
found_download = False
injected = False
proxy_build = any("DIFC_PROXY_IMAGE:" in line and IMAGE.search(line) for line in lines)
consumers = 0

for line in lines:
    if proxy_build and line.strip() == "- name: Start DIFC Proxy":
        result.append(BUILD_STEP)
    if "name: Download container images" in line:
        found_download = True
    elif found_download and not injected and line.strip().startswith("- name:"):
        result.append(BUILD_STEP)
        injected = True
    if any(key in line for key in ("MCP_GATEWAY_DOCKER_COMMAND=", "CLI_PROXY_IMAGE:", "DIFC_PROXY_IMAGE:")):
        line, replacements = IMAGE.subn(LOCAL_IMAGE, line)
        consumers += replacements
    result.append(line)

if injected and consumers:
    with open(lockfile, "w") as f:
        f.writelines(result)

sys.exit(0 if injected and consumers else 1)
