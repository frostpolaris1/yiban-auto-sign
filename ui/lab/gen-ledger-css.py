#!/usr/bin/env python3
"""从 ui/lab/product/product.css 生成 user-next 的组件样式层。

只搬 user-next 使用的 .d- 组件规则、含这类规则的 @media / @supports / @starting-style，
以及对应的 d-* 动画；@font-face、令牌块与全局元素规则不搬。
"""

from __future__ import annotations

import argparse
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SOURCE = ROOT / 'ui' / 'lab' / 'product' / 'product.css'
TARGET = ROOT / 'ui' / 'src' / 'styles' / 'user-next' / 'ledger-components.css'

HEADER = """/*
 * user-next/ledger-components.css — Sign Ledger 设计层的组件规则。
 *
 * 来源：ui/lab/product/product.css（演示稿是设计源）。生成脚本：ui/lab/gen-ledger-css.py。
 * 按 src/user-next 下 TSX 用到的 .d- 组件提取，同组选择器、子元素和动态修饰类一起保留。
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


# 按组件名匹配，例如 d-day__seal 和运行时拼接的 d-day--signed 都属于 d-day。
# 不拆逗号选择器，以保留 :is() 等复合选择器的优先级和原有顺序。
COMPONENT = re.compile(r'(?<![\w-])d-[a-z][a-z0-9]*(?:-[a-z0-9]+)*')


def used_components() -> set[str]:
    return {
        name
        for file in (ROOT / 'ui/src/user-next').rglob('*.tsx')
        for name in COMPONENT.findall(file.read_text(encoding='utf-8'))
    }


def matches(selector: str, components: set[str]) -> bool:
    return '.d-' in selector and not components.isdisjoint(COMPONENT.findall(selector))


def nested_rules(inner: str, components: set[str]) -> list[tuple[str, str]]:
    """提取 @media / @supports / @starting-style 内带 .d- 的直接规则。"""
    parts = []
    for selector, body in split_top_level(inner):
        if selector.startswith('@'):
            continue
        clean = COMMENT.sub('', selector).strip()
        if matches(clean, components):
            parts.append((clean, body))
    return parts


def transform(source: str) -> str:
    components = used_components()
    chunks: list[str] = []
    animations: dict[str, str] = {}
    for prelude, inner in split_top_level(source):
        if prelude.startswith('@'):
            if prelude.startswith(NESTED_AT_RULES):
                rules = nested_rules(inner, components)
                if rules:
                    rendered = '\n'.join(f'{sel} {{{body}}}' for sel, body in rules)
                    chunks.append(f'{prelude} {{\n{rendered}\n}}')
            elif prelude.startswith('@keyframes') and 'd-' in prelude:
                animations[prelude.split()[-1]] = f'{prelude} {{{inner}}}'
            continue
        if matches(prelude, components):
            chunks.append(f'{prelude} {{{inner}}}')
    used = set(re.findall(r'\bd-[\w-]+', '\n'.join(chunks)))
    chunks.extend(rule for name, rule in animations.items() if name in used)
    output = '\n' + '\n\n'.join(chunks) + '\n'
    for old, new in TOKEN_REPLACEMENTS:
        output = output.replace(old, new)
    if '\n\n.d-flow__time {' in output:
        output = output.replace('\n\n.d-flow__time {', '\n\n' + FUTURE_RULES, 1)
    return output


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--check', action='store_true', help='只检查生成物是否与组件和设计稿一致')
    args = parser.parse_args()
    output = HEADER + transform(SOURCE.read_text(encoding='utf-8'))
    if args.check:
        if not TARGET.exists() or TARGET.read_bytes() != output.encode('utf-8'):
            raise SystemExit('ledger-components.css 已过期，请在 ui 目录执行 python lab/gen-ledger-css.py')
        print('ledger-components.css 已同步')
        return
    TARGET.write_bytes(output.encode('utf-8'))
    print(f"wrote {TARGET.relative_to(ROOT).as_posix()} ({len(output.encode('utf-8'))} bytes)")


if __name__ == '__main__':
    main()
