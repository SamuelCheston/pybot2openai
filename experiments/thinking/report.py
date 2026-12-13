"""Render the synthetic Go probe's JSONL as a self-contained local report."""
import json
import sys
from html import escape as h

trials = [json.loads(line) for line in sys.stdin]
if len(trials) != 16 or any(len(t["Repeat"]) != 3 for t in trials):
    raise SystemExit("Expected the complete 16-prompt experiment")


def same(rounds):
    return all(
        all(r[k] == rounds[0][k] for k in ("Reply", "Module", "Candidates"))
        for r in rounds
    )


def cost(rounds):
    return sum(r["Millis"] for r in rounds)


# Labels are for post-run evaluation only. They never enter a prompt.
expected = {
    "What is 2+2? What is 7+5?": (4, 12),
    "What is 9-3? What is 6*7?": (6, 42),
    "2+2等于几？7+5等于几？": (4, 12),
}


def verdict(t):
    parts = t["Split"]
    if t["Prompt"] in expected:
        gold = expected[t["Prompt"]]
        if [r["Reply"] for r in parts] == [f"That's {x}." for x in gold]:
            return "分句答案逐项符合预设结果，实验合并为 " + "、".join(map(str, gold))
        return "未通过两项精确核验，建议交接"
    if t["Group"] == "high":
        return "保留单轮作答供对照，未评定闲聊偏好"
    return "仅供观察，未设自动采用规则"


def show(r, label):
    print(f'<h4>{label} · {r["Millis"]} ms · seed {r["Seed"]}</h4>')
    print(f'<p>{h(r["Prompt"])}</p>')
    for c in r["Candidates"]:
        chosen = c["Module"] == r["Module"] and c["Reply"] == r["Reply"]
        tag = "选中" if chosen else "候选"
        print(f'<div class="{"win" if chosen else "alt"}"><small>{tag} · '
              f'{h(c["Module"])} · 优先级 {c["Priority"]}</small><br>{h(c["Reply"])}</div>')
    if not r["Candidates"]:
        print(f'<p>默认回复 · {h(r["Reply"])}</p>')


print("""<!doctype html><html lang="zh-CN"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>PyBot 多轮对照实验</title>
<style>
body{color:#182c39;background:#f3f6f7;font:16px/1.65 system-ui;margin:0}
main{max-width:940px;margin:auto;padding:4vw}h1{font-size:clamp(26px,4vw,39px);margin:8px 0}
small,b,summary::marker{color:#116657}small{font-weight:650}
details{border:1px solid #d8e2e5;border-radius:10px;margin:12px 0;background:white;overflow-wrap:anywhere}
summary{padding:15px;cursor:pointer}summary:hover{background:#edf6f5}
section{padding:0 18px 18px}h4{margin:22px 0 0;border-top:1px solid #ccdadd;padding-top:14px}
p{margin:6px 0 12px}.alt,.win{padding:10px 14px;margin:6px 0;background:#f4f6fa}
.win{background:#e4f5ee;border-left:3px solid #18836c}.alt small{color:#516674}
</style><main><small>PYBOT · 7d63c7f · 本地合成样例</small><h1>换种子，还是拆问题？</h1>""")
print(f'<p><b>{sum(same(t["Repeat"]) for t in trials)} / {len(trials)}</b> 个问题换种子后候选列表、获选模块和答案完全相同。'
      f'另有 <b>{sum(bool(t["Split"]) for t in trials)}</b> 个问题做了分句对照。</p>')
print("""<p>展开查看每轮回答。单轮取 seed 0，三轮总耗时包含单轮。分句独立计时。
绿色表示 PyBot 原生裁决器选中。优先级不代表置信度。运行时未提供逐项裁决理由，报告只说明实验采用依据。
中文和英文均按原文测试，未接入 FAQ、门户或主模型。</p>""")
for i, t in enumerate(trials, 1):
    if i in (1, 9):
        print("<h2>" + ("高推理下的直接闲聊" if i == 1 else "其他问题的离线探测") + "</h2>")
    a, parts = t["Repeat"], t["Split"] or []
    timing = f'单轮 {cost(a[:1])} ms · 三轮 {cost(a)} ms'
    if parts:
        timing += f' · 拆句 {cost(parts)} ms'
    print(f'<details><summary><strong>{i:02}　{h(t["Prompt"])}</strong><br><small>{timing}</small></summary><section>')
    print(f'<b>{h(verdict(t))}</b><p>单轮最终答案　{h(a[0]["Reply"])}</p>')
    print("<p>三次完全一致，重复调用没有提供新候选。</p>" if same(a) else "<p>三次结果存在差异。</p>")
    for r in a:
        show(r, "整句")
    for j, r in enumerate(parts, 1):
        show(r, f"分句 {j}")
    print("</section></details>")
print("</main></html>")
