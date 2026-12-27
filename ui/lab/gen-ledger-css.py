#!/usr/bin/env python3
"""从 ui/lab/product/product.css 生成 user-next 的组件样式层。

只搬选择器里带 .d- 的顶层规则、含这类规则的 @media / @supports / @starting-style，
以及 d-* 动画；@font-face、令牌块与全局元素规则不搬。
"""

from __future__ import annotations

import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SOURCE = ROOT / 'ui' / 'lab' / 'product' / 'product.css'
TARGET = ROOT / 'ui' / 'src' / 'styles' / 'user-next' / 'ledger-components.css'

HEADER = """/*
 * user-next/ledger-components.css — Sign Ledger 设计层的组件规则。
 *
 * 来源：ui/lab/product/product.css（演示稿是设计源）。生成脚本：ui/lab/gen-ledger-css.py。
 * 只搬选择器里带 .d- 的规则，以及含这类规则的 @media / @supports / @starting-style；
 * 全局元素规则、@font-face、令牌块一律不搬（令牌走 tokens.css + ledger.css 的桥）。
 * 不要手改本文件：改演示稿后重新生成。
 */
"""

NESTED_AT_RULES = ('@media', '@supports', '@starting-style')
COMMENT = re.compile(r'/\*.*?\*/', re.S)

# 生成后把演示稿里的颜色字面量换成 user-next 令牌，保证 token-gate 通过。
TOKEN_REPLACEMENTS = (
    ('color: #ffffff;', 'color: var(--un-c-on-solid);'),
    ('background: #ffffff;', 'background: var(--un-c-surface);'),
    ('box-shadow: 0 1px 2px rgba(0, 0, 0, 0.22);', 'box-shadow: 0 1px 2px var(--un-c-shadow-ink-22);'),
    ('background: rgba(11, 13, 16, 0.48);', 'background: var(--un-overlay);'),
)

# 时线未到节点的空心样式：实装新增，演示稿尚未同步。
FUTURE_RULES = """/* 未到达的节点是空心环：已过与未到必须一眼分得开，否则时线读不出方向。 */
.d-flow__item.is-future .d-flow__dot {
  background: transparent;
  box-shadow: inset 0 0 0 1.5px var(--c-line-strong);
}

.d-flow__item.is-future .d-flow__text b {
  color: var(--c-soft);
}

.d-flow__time {"""


def split_top_level(text: str) -> list[tuple[str, str]]:
    """按大括号配对拆顶层块，跳过块外注释与空白。"""
    blocks: list[tuple[str, str]] = []
    i = 0
    n = len(text)
    while i < n:
        while i < n:
            if text[i].isspace():
                i += 1
            elif text.startswith('/*', i):
                i = text.find('*/', i) + 2
            else:
                break
        if i >= n:
            break
        open_at = text.find('{', i)
        if open_at < 0:
            break
        prelude = text[i:open_at].strip()
        depth = 1
        cursor = open_at + 1
        while cursor < n and depth:
            if text[cursor] == '{':
                depth += 1
            elif text[cursor] == '}':
                depth -= 1
            cursor += 1
        blocks.append((prelude, text[open_at + 1:cursor - 1]))
        i = cursor
    return blocks


def nested_rules(inner: str) -> list[tuple[str, str]]:
    """提取 @media / @supports / @starting-style 内带 .d- 的直接规则。"""
    parts = []
    for selector, body in split_top_level(inner):
        if selector.startswith('@'):
            continue
        clean = COMMENT.sub('', selector).strip()
        if '.d-' in clean:
            parts.append((clean, body))
    return parts


def transform(source: str) -> str:
    chunks: list[str] = []
    for prelude, inner in split_top_level(source):
        if prelude.startswith('@'):
            if prelude.startswith(NESTED_AT_RULES):
                rules = nested_rules(inner)
                if rules:
                    rendered = '\n'.join(f'{sel} {{{body}}}' for sel, body in rules)
                    chunks.append(f'{prelude} {{\n{rendered}\n}}')
            elif prelude.startswith('@keyframes') and 'd-' in prelude:
                chunks.append(f'{prelude} {{{inner}}}')
            continue
        if '.d-' in prelude:
            chunks.append(f'{prelude} {{{inner}}}')
    output = '\n' + '\n\n'.join(chunks) + '\n'
    for old, new in TOKEN_REPLACEMENTS:
        output = output.replace(old, new)
    if '\n\n.d-flow__time {' in output:
        output = output.replace('\n\n.d-flow__time {', '\n\n' + FUTURE_RULES, 1)
    return output


def main() -> None:
    output = HEADER + transform(SOURCE.read_text(encoding='utf-8'))
    TARGET.write_bytes(output.encode('utf-8'))
    print(f'wrote {TARGET.relative_to(ROOT).as_posix()} ({len(output)} bytes)')


if __name__ == '__main__':
    main()
