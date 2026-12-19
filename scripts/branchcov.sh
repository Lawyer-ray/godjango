#!/usr/bin/env bash
# 分支（条件）覆盖率一键复跑：对核心 7 包逐个跑 gobco -branch，汇总条件覆盖数。
#
# gobco 仅作为外部可选工具，不写入 go.mod：
#   GOBIN=/tmp/gobin go install github.com/moneyforward/gobco@latest
#   GOBIN=${GOBIN:-/tmp/gobin} scripts/branchcov.sh
set -u

GOBIN=${GOBIN:-/tmp/gobin}
GOBCO=${GOBCO:-$GOBIN/gobco}
if [ ! -x "$GOBCO" ]; then
  echo "找不到 gobco：$GOBCO" >&2
  echo "请先执行: GOBIN=$GOBIN go install github.com/moneyforward/gobco@latest" >&2
  exit 1
fi

PKGS=(admin auth jobs migrations orm signals sse)
total_cov=0
total_all=0
for pkg in "${PKGS[@]}"; do
  out=$("$GOBCO" -branch "./$pkg" 2>&1)
  line=$(printf '%s\n' "$out" | grep 'Branch coverage:' | tail -1)
  cov=$(printf '%s\n' "$line" | sed -E 's/.*Branch coverage: ([0-9]+)\/([0-9]+).*/\1/')
  all=$(printf '%s\n' "$line" | sed -E 's/.*Branch coverage: ([0-9]+)\/([0-9]+).*/\2/')
  if [ -z "$cov" ]; then
    echo "$pkg: 失败（无 Branch coverage 输出）" >&2
    printf '%s\n' "$out" | tail -5 >&2
    exit 1
  fi
  pct=$(awk -v c="$cov" -v a="$all" 'BEGIN { printf "%.1f", (a > 0 ? 100 * c / a : 100) }')
  printf '| `%s` | %s/%s | %s%% |\n' "$pkg" "$cov" "$all" "$pct"
  total_cov=$((total_cov + cov))
  total_all=$((total_all + all))
done
total_pct=$(awk -v c="$total_cov" -v a="$total_all" 'BEGIN { printf "%.1f", (a > 0 ? 100 * c / a : 100) }')
printf '| **合计** | **%s/%s** | **%s%%** |\n' "$total_cov" "$total_all" "$total_pct"
