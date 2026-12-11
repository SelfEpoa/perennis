#!/bin/sh
# 重命名 Go module 路径。用法：
#   ./scripts/rename-module.sh github.com/<你的用户名>/<仓库名>
#
# 只改 import 路径与 go.mod，不碰运行时行为。改完请跑：
#   go build ./... && go test ./...
set -eu

if [ $# -ne 1 ]; then
  echo "用法: $0 github.com/<user>/<repo>" >&2
  exit 1
fi

NEW="$1"
OLD="github.com/jarvis-agent/jarvis"

if [ ! -f go.mod ]; then
  echo "请在仓库根目录执行" >&2
  exit 1
fi

echo "module: $OLD  →  $NEW"

# 只改 .go 与 go.mod，绝不碰 node_modules / webdist / bin
files=$(grep -rl "$OLD" go.mod $(find . -name '*.go' -not -path './web/node_modules/*') 2>/dev/null || true)
if [ -z "$files" ]; then
  echo "没找到需要修改的文件（可能已经改过了）"
  exit 0
fi

for f in $files; do
  sed -i "s|$OLD|$NEW|g" "$f"
done

echo "已修改 $(echo "$files" | wc -l | tr -d ' ') 个文件："
echo "$files" | sed 's/^/  /'
echo
echo "下一步："
echo "  go build ./... && go test ./..."
