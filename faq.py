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


class PortalFAQ:
    def __init__(self, entries):
        self.entries = [
            (answer, [terms for question in questions if (terms := _terms(question))])
            for questions, answer in entries
        ]
        frequencies = Counter()
        for _, variants in self.entries:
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
        for answer, variants in self.entries:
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
                    matched[answer] = variant
        ranked = sorted(scores, key=scores.get, reverse=True)
        if not ranked or scores[ranked[0]] < 0.72:
            return None
        if len(ranked) > 1 and scores[ranked[0]] - scores[ranked[1]] < 0.08:
            return None
        return ranked[0], matched[ranked[0]]

    def _answer(self, question):
        query = _terms(question)
        found = self._retrieve(query)
        if found is None:
            return None
        evidence, variant = found
        # Refuse to answer a different subject with a generic entry.
        subject = query - _INTENTS - _GENERIC
        if subject - variant - _terms(evidence):
            return None
        # For a specific link, use the relevant labeled line in a directory of
        # links. Keep the source passage intact if it has no clear single line.
        if "address" in query or "access" in query:
            lines = [line for line in evidence.splitlines() if re.search(r"https?://", line)]
            if len(lines) > 1:
                subject = query - _INTENTS
                ranked = sorted(lines, key=lambda line: self._weight(subject & _terms(line)), reverse=True)
                first, second = ranked[:2]
                if self._weight(subject & _terms(first)) > self._weight(subject & _terms(second)):
                    return first
        return evidence

    def respond(self, text, memory):
        if not memory.get(FAQ_ENABLED):
            return None
        questions = [part.strip() for part in _CLAUSE.split(text) if part.strip()]
        if not questions:
            return None
        answers = [self._answer(question) for question in questions]
        if all(answers):
            return "\n\n".join(dict.fromkeys(answers))


def install_faq(runtime, entries):
    if not entries:
        return None
    faq = PortalFAQ(entries)
    runtime._HANDLERS.insert(0, (FAQ_MODULE, FAQ_PRIORITY, faq.respond))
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
