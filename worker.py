"""Private JSON-lines bridge. Only PyBot and its mutable memories live here."""

import json
import random
import sys
from contextlib import suppress
from copy import deepcopy

from cachetools import TTLCache

# Keep any prints from PyBot off the protocol channel.
output = sys.stdout
sys.stdout = sys.stderr

from bot import runtime  # noqa: E402

snapshots = TTLCache(maxsize=64, ttl=300)


def restore(history):
    """返回 (记忆, 命中快照的历史长度)。未命中时长度为 0，按原文重放全部历史。"""
    for size in range(len(history), 0, -1):
        snapshot = snapshots.get(history[:size])
        if snapshot is not None:
            memory = deepcopy(snapshot)
            break
    else:
        size, memory = 0, {}

    # Replay the exact client replies through the pinned runtime.turn hooks.
    # Isolate hook failures as upstream does.
    for user, assistant in history[size:]:
        for _, _, observe in runtime._OBSERVERS:
            with suppress(Exception):
                observe(user, memory)
        for _, _, after in runtime._AFTER:
            with suppress(Exception):
                after(user, assistant, memory)
        memory.setdefault("turns", []).append({"user": user, "bot": assistant, "module": None})
    return memory, size


def answer(request):
    history = tuple(map(tuple, request["history"]))
    prompt = request["prompt"]
    random.seed(request.get("seed"))
    memory, restored = restore(history)
    memory[FAQ_ENABLED] = request.get("faq", False)
    # Portal 下发的英文副本只用于形成候选，原问始终查原资料。
    copy = english_copy(entries, request.get("faq_english")) if faq is not None else None
    if faq is not None:
        faq.active["faq"] = copy
        faq.active["trace"] = None
    result = runtime.turn(prompt, memory)
    memory.pop(FAQ_ENABLED, None)
    reply = result["reply"]
    if faq is not None:
        result["faq_trace"] = faq.active["trace"] if result.get("module") == FAQ_MODULE else []
        faq.active["faq"] = None
        faq.active["trace"] = None
    # The untranslated task is checked against the same FAQ data. It never
    # reaches the conversation, the memory or the candidates. Without a
    # translated question the working question itself is the original.
    source = request.get("source_prompt") or (prompt if copy is not None else "")
    result["faq_verified"] = bool(source)
    if source:
        resolved = faq.resolve(source, {FAQ_ENABLED: True}) if faq is not None else None
        result["source_faq"] = resolved[0] if resolved else ""
        result["source_faq_trace"] = resolved[1] if resolved else []
    # 内部诊断：命中快照的历史长度与重放轮数，不进入 HTTP 契约。
    result["memory"] = {"restored": restored, "replayed": len(history) - restored, "hit": restored > 0}
    # Only a verbatim full reply can match. Edited or shortened replies miss.
    snapshots[history + ((prompt, reply),)] = memory
    if not request.get("experiment"):
        result.pop("candidates", None)
    return result


if not runtime._HANDLERS:
    raise RuntimeError("PyBot handlers failed to load")
entries = json.loads(sys.stdin.readline()) or []
faq = install_faq(runtime, [(entry["questions"], entry["answer"]) for entry in entries])
print('{"ready":true}', file=output, flush=True)
for line in sys.stdin:
    print(json.dumps(answer(json.loads(line))), file=output, flush=True)
