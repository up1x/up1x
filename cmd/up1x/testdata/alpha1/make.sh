#!/bin/sh
# Makes shop/up1x.lock and store/ anew with the released up1x of the version $1, in a new container:
#
#   docker run --rm --hostname devbox -v "$PWD:/data" golang:1.27-bookworm sh /data/make.sh 0.1.0-alpha.1
#
# The container has no keyring, so the key of the store is in a file.
set -eu
if [ "$(id -u)" = 0 ]; then
	useradd --create-home --shell /bin/sh dev
	cp -R /data/shop /home/dev/shop
	chown -R dev /home/dev/shop
	su dev -c "cd /home/dev/shop && sh /data/make.sh $1"
	rm -rf /data/store
	mkdir /data/store
	cp /home/dev/shop/up1x.lock /data/shop/
	cp /home/dev/made/* /data/store/
	chown -R "$(stat -c %u:%g /data/make.sh)" /data/store /data/shop/up1x.lock
	exit
fi

curl -fsSL "https://raw.githubusercontent.com/up1x/up1x/v$1/install.sh" | UP1X_VERSION=$1 sh
PATH=$HOME/.local/bin:$PATH
export PATH

# The lamp of the workspace.
mkdir /tmp/lamp
echo '{"lit": false}' >/tmp/lamp/kitchen
python3 -m http.server --bind 127.0.0.1 --directory /tmp/lamp 8000 >/dev/null 2>&1 &

up1x trust
up1x apply
echo not-a-real-token | up1x secret set api-token
up1x run hello
up1x run check-token
up1x run kitchen
! up1x run release

# An object that no file declares comes from an AI agent, in two steps.
python3 - <<'PY'
import json, subprocess
p = subprocess.Popen(["up1x", "mcp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
def call(id, method, params):
    p.stdin.write(json.dumps({"jsonrpc": "2.0", "id": id, "method": method, "params": params}) + "\n")
    p.stdin.flush()
    answer = json.loads(p.stdout.readline())
    return answer["result"]
call(1, "initialize", {"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"name": "test", "version": "1"}})
objects = [{"apiVersion": "exec.up1x.dev/v1alpha1", "kind": "Command", "metadata": {"name": "from-the-api"},
            "spec": {"argv": ["echo", "stored through the API"]}}]
dry = call(2, "tools/call", {"name": "up1x_apply", "arguments": {"objects": objects}})
done = call(3, "tools/call", {"name": "up1x_apply", "arguments": {"objects": objects, "diffId": dry["structuredContent"]["diffId"]}})
assert not done.get("isError")
PY

# A few Runs of the schedule, and none that is cut off.
sleep 3
up1x stop trigger/often source/often
up1x start trigger/often source/often
store=$(cat .up1x/store-path)
pid=$(pgrep -u dev -f 'up1x kernel')
kill "$pid"
while kill -0 "$pid" 2>/dev/null; do sleep 0.1; done
mkdir "$HOME/made"
find "$store" -maxdepth 1 -type f ! -name '*.lock' ! -name '*.log' -exec cp {} "$HOME/made/" \;
