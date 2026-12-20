"""115 offline list paging and 里番 release-name parsing (both broke the 真面目なキミにハマるカラダ ingest, 2026-12-20)."""
from conftest import H, task

from prowlarr115 import adult, clients


class _Paged(clients.Cloud115):
    """Cloud115 with the HTTP layer replaced: 30 tasks per page, newest first."""

    def __init__(self, hashes):
        self.hashes, self.pages_read = hashes, []

    def _sign(self):
        return {}

    def _req(self, url, data=None):
        page = data["page"]
        self.pages_read.append(page)
        chunk = self.hashes[(page - 1) * 30: page * 30]
        return {"tasks": [{"info_hash": h} for h in chunk], "page_count": (len(self.hashes) + 29) // 30}


HASHES = [f"{i:040x}" for i in range(300)]


def test_list_stops_after_default_pages_when_nothing_is_missing():
    c = _Paged(HASHES)
    c.tasks(3, want={HASHES[5]})
    assert c.pages_read == [1, 2, 3]


def test_list_keeps_paging_for_an_old_resubmitted_hash():
    # 115 answers 「任务已存在」 for a hash it already has; the task stays where it was added (page 9 here)
    c = _Paged(HASHES)
    got = c.tasks(3, want={HASHES[250].upper()})
    assert HASHES[250] in got and c.pages_read == list(range(1, 10))


def test_list_gives_up_at_the_last_page():
    c = _Paged(HASHES)
    assert "f" * 40 not in c.tasks(3, want={"f" * 40})
    assert c.pages_read == list(range(1, 11))


def test_tracking_round_asks_115_for_its_downloading_hashes(env):
    env.s.tasks = {H: task()}
    env.c115.list_[H] = {"status": 1, "percentDone": 10, "size": 1 << 30, "name": "x.mkv"}
    env.p.run()
    assert env.c115.wanted == {H}


def test_japanese_name_ends_at_its_closing_parenthesis():
    t = "[Emotion] Majime na Kimi ni Hamaru Karada The Animation (真面目なキミにハマるカラダ THE ANIMATION) - English Softsubs"
    assert adult.series_names(t) == ("Majime na Kimi ni Hamaru Karada The Animation", ["真面目なキミにハマるカラダ THE ANIMATION"])


def test_japanese_name_with_nested_and_truncated_parentheses():
    assert adult.series_names("Akogare no Ano Hito to (憧れのあの女（ひと）と) [DVDRip]")[1] == ["憧れのあの女（ひと）と"]
    assert adult.series_names("Kyonyuu ga Tsuma 01-02 (English subs) [DVDRip 576p] (巨乳が2人…妻 ")[1][0] == "巨乳が2人…妻"


def _adult(found):
    a = object.__new__(adult.Adult)
    a.asked = []
    a.bgm_identify = lambda *titles: (a.asked.append(titles), found)[1]
    a.ol, a.h_lib = type("OL", (), {"get": lambda self, p: None})(), "/lib/里番"
    return a


def test_finishing_retries_bangumi_with_the_japanese_name_from_the_release():
    bgm = {"id": 698620, "name": "真面目なキミにハマるカラダ THE ANIMATION", "name_cn": "个性认真的你与令人沉溺的身体"}
    a = _adult(None)
    entry = {"folder": "Majime", "lib": "Majime", "episodes": {}, "bgm_tried": 0}
    a.ensure_lib(entry, "真面目なキミにハマるカラダ THE ANIMATION", "Majime na Kimi ni Hamaru Karada")
    assert entry["names"] == ["真面目なキミにハマるカラダ THE ANIMATION"]
    a.bgm_identify = lambda *titles: (a.asked.append(titles), bgm)[1]
    # the strm step only knows the romaji series name; a manual submit retries even inside the daily window
    lib = a.ensure_lib(entry, "Majime na Kimi ni Hamaru Karada", force=True)
    assert a.asked[-1][0] == "真面目なキミにハマるカラダ THE ANIMATION"
    assert entry["bgm"] == bgm and lib.endswith("[bangumiid=698620]")


def test_daily_window_holds_without_force():
    a = _adult(None)
    entry = {"folder": "X", "lib": "X", "episodes": {}, "bgm_tried": adult.now()}
    a.ensure_lib(entry, "Some Title")
    assert a.asked == []
