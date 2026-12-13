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
    return memory


def answer(request):
    history = tuple(map(tuple, request["history"]))
    prompt = request["prompt"]
    random.seed(request.get("seed"))
    memory = restore(history)
    memory[FAQ_ENABLED] = request.get("faq", False)
    result = runtime.turn(prompt, memory)
    memory.pop(FAQ_ENABLED, None)
    reply = result["reply"]
    # The untranslated task is checked against the same FAQ data. It never
    # reaches the conversation, the memory or the candidates.
    source = request.get("source_prompt")
    if source:
        result["source_faq"] = (faq.respond(source, {FAQ_ENABLED: True}) or "") if faq is not None else ""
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
