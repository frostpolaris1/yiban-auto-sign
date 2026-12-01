#!/usr/bin/env bash
# 重新生成 core/user 内嵌的一次性邮箱域名表（email_blocklist.txt）。
#
# 底本：本仓库历史提交里的旧线数据文件（上游为
# github.com/disposable-email-domains/disposable-email-domains，CC0 1.0）。
# 处理：去 CRLF、去前导点、小写 trim、删误收项、LC_ALL=C sort -u、写头部注释。
# 排序必须钉 C locale：UTF-8 collation 下标点权重不同，同数据两次生成会乱序。
# 用法：bash server/scripts/gen_email_blocklist.sh [源 rev]（默认 4baef5fd）。
# 重新生成后必须跑 core/user 全测：守卫用例钉住条目下限、去重、
# 占位域与合法大厂域不得入表。
set -euo pipefail

REV="${1:-4baef5fd}"
SRC_PATH="yiban/core/email_blocklist.txt"
OUT="$(cd "$(dirname "$0")/.." && pwd)/internal/core/user/email_blocklist.txt"

# 误收删除清单：真实邮箱服务商，上游清单混入的历史噪声。
# 追加前先对照「它是否整域即一次性服务」，不确定就不删。
FP_EXCLUDE='^21cn\.com$'

git -C "$(dirname "$OUT")/../.." show "$REV:$SRC_PATH" \
  | tr -d '\r' \
  | sed 's/^[[:space:]]*\.//; s/^[[:space:]]*//; s/[[:space:]]*$//' \
  | tr 'A-Z' 'a-z' \
  | grep -v '^#' | grep -v '^$' | grep -Ev "$FP_EXCLUDE" \
  | grep -E '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$' \
  | LC_ALL=C sort -u > "$OUT.tmp"

{
  echo "# 一次性/临时邮箱域名表（注册入口拦截用）。本文件由生成脚本产出，勿手改。"
  echo "# 生成：bash server/scripts/gen_email_blocklist.sh [源 rev]"
  echo "# 底本：git show $REV:$SRC_PATH（该提交日期 2026-10-25；其中旧表的上游快照日期 2026-08-28）"
  echo "# 上游：https://github.com/disposable-email-domains/disposable-email-domains（CC0 1.0 公共领域）"
  echo "# 删改：误收项见生成脚本 FP_EXCLUDE；占位域与合法大厂域的排除由 core/user 守卫用例钉住。"
  echo "# 匹配：祖先域命中——表内 x.com 连带拦 sub.x.com。"
  cat "$OUT.tmp"
} > "$OUT"
rm "$OUT.tmp"

echo "wrote $OUT: $(wc -l < "$OUT") lines (data $(( $(wc -l < "$OUT") - 6 )))"
