import argparse
import json
import re
import time
import urllib.request
parser = argparse.ArgumentParser(description="Compare the PyBot development tiers on eight synthetic inputs.")
parser.add_argument("--url", default="http://127.0.0.1:2801/v1/chat/completions")
url = parser.parse_args().url
cases = [
    ("en", "greeting", "Hello", [], []),
    ("zh", "greeting", "你好", [], []),
    ("en", "arithmetic", "What is 2+2? What is 7+5?", ["What is 2+2?", "What is 7+5?"], [4,12]),
    ("en", "arithmetic", "What is 9-3? What is 6*7?", ["What is 9-3?", "What is 6*7?"], [6,42]),
    ("zh", "arithmetic", "2+2等于几？7+5等于几？", ["2+2等于几？", "7+5等于几？"], [4,12]),
    ("en", "navigation", "Where is the website?", [], []),
    ("zh", "navigation", "官网地址", [], []),
    ("zh", "mixed", "你好！这个门户是什么？", ["你好！", "这个门户是什么？"], []),
]
def call(prompt, model):
    request = urllib.request.Request(url, json.dumps({
        "model":model, "messages":[{"role":"user","content":prompt}], "seed":0, "stream":True,
        "pybot_experiment":{"faq":True,"debug":True}}).encode(), {"Content-Type":"application/json"})
    start = time.monotonic()
    first = None
    answer, faq, rounds, timeouts, statuses = "", "", [], [], []
    with urllib.request.urlopen(request, timeout=180) as response:
        for line in response:
            if not line.startswith(b"data:"): continue
            raw = line[5:].strip()
            if raw == b"[DONE]": break
            delta = json.loads(raw)["choices"][0]["delta"]
            answer += delta.get("content","")
            faq += delta.get("pybot_faq", {}).get("text","")
            event = delta.get("pybot_round", {})
            if event.get("area") == "meta": rounds.append("")
            if event.get("area") == "reply": rounds[-1] += event["text"]
            if first is None and (answer or faq or any(rounds)):
                first = int((time.monotonic()-start)*1000)
            if delta.get("pybot_status"): statuses.append(delta["pybot_status"])
            diagnostic=delta.get("pybot_debug",{})
            if "overrunMs" in diagnostic:
                timeouts.append(diagnostic)
    total = int((time.monotonic()-start)*1000)
    return {"answer":answer,"faq":faq,"round_replies":rounds,"first_ms":first,"total_ms":total,"round_count":len(rounds),"timeouts":timeouts,"statuses":statuses}

def evaluate(lang, intent, text, expected):
    text=text.lower()
    if intent == "arithmetic":
        # Only count expected numbers given as answers, no matching questions or echoed operands.
        hits = [bool(re.search(r"(?:\bequals\s+|\bis\s+|\bthat's\s+|=\s*|等于\s*|^\s*)"+str(n)+r"(?!\d)",text,re.M)) for n in expected]
        return "complete" if all(hits) else "partial" if any(hits) else "off-topic"
    greeting = bool(re.search(r"\b(?:hi|hello|hey)\b",text)) if lang=="en" else bool(re.search(r"你好|您好|嗨",text))
    website = "https://samuelcheston.com" in text
    portal_description = bool(re.search(r"个人|作品|项目|问答",text))
    if intent == "greeting": return "complete" if greeting else "off-topic"
    if intent == "navigation": return "complete" if website else "off-topic"
    return "complete" if greeting and portal_description else "partial" if greeting or portal_description else "off-topic"

for lang,intent,prompt,pieces,expected in cases:
    for strategy in ("single","split","thinking","deep-thinking"):
        if strategy == "split" and not pieces:
            continue
        if strategy == "split":
            calls=[call(piece,"pybot") for piece in pieces]
            data = {"answer":"\n".join(call["answer"] for call in calls),"faq":"\n".join(call["faq"] for call in calls).strip(),
                    "round_replies":[reply for call in calls for reply in call["round_replies"]],
                    "first_ms":calls[0]["first_ms"],"total_ms":sum(call["total_ms"] for call in calls),
                    "round_count":sum(call["round_count"] for call in calls),
                    "timeouts":[timeout for call in calls for timeout in call["timeouts"]],
                    "statuses":[status for call in calls for status in call["statuses"]]}
        else:
            data = call(prompt, "pybot" if strategy=="single" else "pybot-"+strategy)
        data["answer_score"] = "error" if data["statuses"] else evaluate(lang,intent,data["answer"],expected)
        data["faq_score"] = evaluate(lang,intent,data["faq"],expected) if data["faq"] else "unmatched"
        nonempty = [reply for reply in data["round_replies"] if reply]
        data["repeated_round_replies"] = len(nonempty)-len(set(nonempty))
        print(json.dumps(dict(language=lang,intent=intent,prompt=prompt,strategy=strategy,**data),ensure_ascii=False),flush=True)
