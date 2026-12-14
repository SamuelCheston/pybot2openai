"""Retrieve FAQ evidence and compose a candidate for the PyBot runtime."""
import math
import re
import unicodedata
from collections import Counter

FAQ_MODULE = "portal_faq"
FAQ_PRIORITY = 100
FAQ_ENABLED = "portal_faq_enabled"

# Keep product names and distinguishing words such as "classic" in the query.
_ALIASES = {
    r"官网|官方网站|官方站|主页|首页|网站|站点|\b(?:home\s?page|web\s?site)\b": " site ",
    r"链接|网址|地址|在哪(?:里|儿)?|哪里|\b(?:urls?|links?|address(?:es)?|where)\b": " address ",
    r"什么是|是什么|做什么|干什么|\bwhat (?:is|are)\b": " definition ",
    r"查看|打开|访问|进入|怎么去|如何去|\b(?:visit|open|access)\b": " access ",
    r"麻烦|请问|请给我|能不能|可不可以|能给我|告诉我|我想|一下|可以|怎么|如何|你们的|的|吗|呢": " ",
}
_STOP = set("a an the for of to me my is are do does can could would you your i want need please tell give get find go help show".split())
_INTENTS = {"address", "definition", "access"}
# Generic words never block a match on their own.
_GENERIC = {"portal", "page", "home", "link", "url", "website", "homepage", "official", "门户", "官方", "入口"}
_TOKEN = re.compile(r"[a-z0-9]+(?:[._-][a-z0-9]+)*|[\u3400-\u9fff]+")
_CLAUSE = re.compile(r"[。！？；;!?\n]+|(?i:\s+(?:and then|and also|then)\s+)")
_LINK = re.compile(r"https?://[^\s<>()\[\]{}\"'`]+")


def _terms(text):
    text = unicodedata.normalize("NFKC", text).casefold()
    for alias, replacement in _ALIASES.items():
        text = re.sub(alias, replacement, text)
    terms = set()
    for token in _TOKEN.findall(text):
        if token in _STOP:
            continue
        if "\u3400" <= token[0] <= "\u9fff" and len(token) > 1:
            terms.update(a + b for a, b in zip(token, token[1:]))
        else:
            terms.add(token)
    return terms


def _key(question):
    """规范化问法，用于识别同名问法。"""
    text = question.strip().rstrip("?!。？！.").strip()
    return " ".join(text.split()).lower()


def _links(line):
    return sorted(_LINK.findall(line))


class PortalFAQ:
    def __init__(self, entries, indices=None):
        if indices is None:
            indices = range(len(entries))
        # 每条记录保留来源条目序号，供原问与译问按条目和行号核对。
        self.entries = [
            (index, answer, [terms for question in questions if (terms := _terms(question))])
            for index, (questions, answer) in zip(indices, entries)
        ]
        frequencies = Counter()
        for _, _, variants in self.entries:
            frequencies.update(set().union(*variants))
        self.weights = {
            term: 1 + math.log((len(self.entries) + 1) / (count + 1))
            for term, count in frequencies.items()
        }

    def _weight(self, terms):
        return sum(self.weights.get(term, 4.5) for term in sorted(terms))

    def _retrieve(self, query):
        if query == {"access", "site"}:
            query = {"address", "site"}
        if "address" in query:
            query = query - {"access"}
        if not query - _INTENTS:
            return None
        scores = {}
        matched = {}
        query_weight = self._weight(query)
        for index, answer, variants in self.entries:
            for variant in variants:
                shared = query & variant
                if not shared - _INTENTS:
                    continue
                overlap = self._weight(shared)
                if overlap / query_weight < 0.63:
                    continue
                score = 2 * overlap / (query_weight + self._weight(variant))
                if score > scores.get(answer, 0):
                    scores[answer] = score
                    matched[answer] = (variant, index)
        ranked = sorted(scores, key=scores.get, reverse=True)
        if not ranked or scores[ranked[0]] < 0.72:
            return None
        if len(ranked) > 1 and scores[ranked[0]] - scores[ranked[1]] < 0.08:
            return None
        return ranked[0], matched[ranked[0]]

    def _resolve(self, question):
        """返回 (正文, 来源条目, 采纳行号)；整条答案的行号为 None。"""
        query = _terms(question)
        found = self._retrieve(query)
        if found is None:
            return None
        evidence, (variant, index) = found
        # Refuse to answer a different subject with a generic entry.
        subject = query - _INTENTS - _GENERIC
        if subject - variant - _terms(evidence):
            return None
        # For a specific link, use the relevant labeled line in a directory of
        # links. Keep the source passage intact if it has no clear single line.
        if "address" in query or "access" in query:
            numbered = [
                (number, line)
                for number, line in enumerate(evidence.splitlines())
                if re.search(r"https?://", line)
            ]
            if len(numbered) > 1:
                subject = query - _INTENTS
                ranked = sorted(numbered, key=lambda item: self._weight(subject & _terms(item[1])), reverse=True)
                (first_number, first), (_, second) = ranked[:2]
                if self._weight(subject & _terms(first)) > self._weight(subject & _terms(second)):
                    return first, index, first_number
        return evidence, index, None

    def resolve(self, text, memory):
        """返回 (回答, 采纳范围) 或 None。采纳范围按子问顺序记录条目与行号。"""
        if not memory.get(FAQ_ENABLED):
            return None
        questions = [part.strip() for part in _CLAUSE.split(text) if part.strip()]
        if not questions:
            return None
        resolved = [self._resolve(question) for question in questions]
        if not all(resolved):
            return None
        seen = {}
        for answer, index, line in resolved:
            seen.setdefault(answer, (index, line))
        return "\n\n".join(seen), [{"entry": index, "line": line} for index, line in seen.values()]

    def respond(self, text, memory):
        resolved = self.resolve(text, memory)
        return resolved[0] if resolved else None


def english_copy(entries, copy):
    """校验并装载 Portal 下发的 FAQ 英文副本。

    副本只替换能按来源条目和行号精确对应的条目，其余条目沿用原资料。机器译出的
    问法与其他条目的人工问法同名时一律丢弃，不覆盖人工条目。
    """
    if not copy or not entries:
        return None
    human = {}
    for index, entry in enumerate(entries):
        for question in entry["questions"]:
            human.setdefault(_key(question), index)
    owners = {}
    replaced = {}
    for item in copy:
        if not isinstance(item, dict):
            continue
        index = item.get("index")
        questions = item.get("questions")
        answer = item.get("answer")
        if isinstance(index, bool) or not isinstance(index, int) or not 0 <= index < len(entries):
            continue
        if index in replaced:
            continue
        if not isinstance(questions, list) or not isinstance(answer, str) or not answer.strip():
            continue
        original = entries[index]["answer"]
        # 按来源条目和行号关联原答，并保留链接对应关系。
        if [_links(line) for line in answer.splitlines()] != [_links(line) for line in original.splitlines()]:
            continue
        kept = []
        for question in questions:
            if not isinstance(question, str) or not question.strip():
                continue
            key = _key(question)
            if not key or key in owners:
                continue
            # 机器译出的同名问法不能覆盖其他条目的人工问法。
            if human.get(key, index) != index:
                continue
            owners[key] = index
            kept.append(question)
        if not kept:
            continue
        replaced[index] = (kept, answer)
    if not replaced:
        return None
    prepared = [
        (index, replaced[index][0], replaced[index][1]) if index in replaced
        else (index, entry["questions"], entry["answer"])
        for index, entry in enumerate(entries)
    ]
    return PortalFAQ(
        [(questions, answer) for _, questions, answer in prepared],
        [index for index, _, _ in prepared],
    )


def install_faq(runtime, entries):
    if not entries:
        return None
    faq = PortalFAQ(entries)
    # 请求级英文副本与采纳范围。worker 每次只处理一个请求，结束后复位。
    active = {"faq": None, "trace": None}
    faq.active = active

    def respond(text, memory):
        resolved = (active["faq"] or faq).resolve(text, memory)
        active["trace"] = resolved[1] if resolved else None
        return resolved[0] if resolved else None

    runtime._HANDLERS.insert(0, (FAQ_MODULE, FAQ_PRIORITY, respond))
    native_choose = runtime._ARBITER

    def choose(text, memory, candidates):
        # A supported FAQ answer takes precedence over general conversation.
        for index, candidate in enumerate(candidates):
            if candidate["module"] == FAQ_MODULE:
                return index
        if native_choose is not None:
            return native_choose(text, memory, candidates)
        return 0

    runtime._ARBITER = choose
    return faq
