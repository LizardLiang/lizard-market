'use strict';

// Size budget for hook output. Claude Code caps every hook additionalContext
// string and every plain hook stdout at 10,000 characters
// (https://code.claude.com/docs/en/hooks.md, "JSON output"). Past the cap it
// saves the text to a file and injects only a 2,000-character preview, and
// never asks the model to read the file. The budget leaves 500 characters of
// margin under that cap.
const HOOK_OUTPUT_BUDGET = 9500;

// Protocol sections in the order they are dropped when the output is over
// budget. Output Format is not listed: it carries the output constraint and is
// never dropped.
const DROP_ORDER = [
  'Document Selection',
  'Auto-Discovery',
  'Document Creation',
  'Timestamp Standard',
  'Status Updates via Kratos CLI',
  'Missing Required Input',
  'Artifact Edits',
  'Plain Language',
  'Interactive Questions',
  'Flow Trace',
  'Boundaries',
];

function dropNotice(titles, root) {
  return `Protocol sections cut by the hook cap: ${titles.join(', ')}. Read only those sections in ${root}/references/agent-protocol.md; for them this overrides the "Do NOT read that file" line above.`;
}

// Joins `head` parts (kept whole) and `body` (a composed protocol block) with
// blank lines. While the result exceeds `budget`, removes whole `## ` sections
// of the body in DROP_ORDER and appends one line naming them. When the head
// parts alone exceed `budget`, every droppable section goes and the result is
// still over budget: the function fails open and returns it. Lessons are capped
// at 5 entries of at most 200 characters by `feedback add`, so with the
// one-line head parts that cannot happen in practice.
function fitToBudget(head, body, root, budget = HOOK_OUTPUT_BUDGET) {
  const join = (b, notice) => [...head, b, notice].filter(Boolean).join('\n\n');
  if (!body) return join('', null);
  let text = join(body, null);
  if (text.length <= budget) return text;

  const chunks = body.split('\n## ');
  const dropped = [];
  const titleOf = (chunk) => chunk.split('\n')[0].trim();
  const rebuild = () => {
    const kept = chunks.filter((c) => c !== null).join('\n## ');
    return join(kept, dropped.length ? dropNotice(dropped, root) : null);
  };
  for (const name of DROP_ORDER) {
    const i = chunks.findIndex((c, idx) => idx > 0 && c !== null && titleOf(c).startsWith(name));
    if (i < 0) continue;
    dropped.push(titleOf(chunks[i]));
    chunks[i] = null;
    text = rebuild();
    if (text.length <= budget) break;
  }
  return text;
}

// Joins plain-text blocks with newlines and keeps the printed total (the join
// plus the newline console.log adds) within `budget`. A block with a `rank` may
// be cut: while the total is over budget, every block of the lowest remaining
// rank is replaced by its `notice` (one line naming the file to read; blocks
// sharing one notice print it once) or dropped when it has none. A block with
// no rank is never cut. When the ranked blocks are gone and the total is still
// over budget the function fails open and returns it.
function fitBlocks(blocks, budget = HOOK_OUTPUT_BUDGET) {
  const items = blocks.filter((b) => b && b.text).map((b) => ({ ...b, shown: b.text }));
  const render = () => {
    const seen = new Set();
    return items
      .map((b) => b.shown)
      .filter((t) => {
        if (!t || seen.has(t)) return false;
        seen.add(t);
        return true;
      })
      .join('\n');
  };
  const ranks = [...new Set(items.filter((b) => b.rank).map((b) => b.rank))].sort((a, b) => a - b);
  for (const rank of ranks) {
    if (render().length + 1 <= budget) break;
    for (const b of items) if (b.rank === rank) b.shown = b.notice || '';
  }
  return render();
}

module.exports = { HOOK_OUTPUT_BUDGET, DROP_ORDER, fitToBudget, fitBlocks };
