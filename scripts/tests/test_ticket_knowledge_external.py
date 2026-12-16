import importlib.util
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "ticket-knowledge-external.py"
SPEC = importlib.util.spec_from_file_location("ticket_knowledge_external", SCRIPT)
EVAL = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(EVAL)


class TicketKnowledgeExternalTests(unittest.TestCase):
    def test_checks_permissions_beyond_chunks_selected_for_model(self):
        documents = {
            key: {"title": key, "url": f"https://example.com/{key}"}
            for key in ("one", "two", "restricted")
        }
        ids = {key: f"doc-{key}" for key in documents}
        trial = EVAL.Trial(
            "http://localhost", None, {}, "restricted", "fixed",
            documents, ids, "", {"one", "two"},
        )
        hits = [
            {"chunk_id": key, "doc_id": doc_id, "content": "Source excerpt"}
            for key, doc_id in ids.items()
        ]
        with self.assertRaisesRegex(RuntimeError, "received inaccessible restricted"):
            trial.add(hits)
        self.assertEqual(trial.evidence, [])

    def test_does_not_silently_normalize_citations(self):
        evidence = [{"chunk_id": "chunk", "text": "A source paragraph.\nA second paragraph."}]
        citation = {"chunk_id": "chunk", "quote": "A source paragraph.\nA second paragraph."}
        draft = {"claims": [{"text": "A claim", "citations": [citation]}]}
        self.assertTrue(EVAL.citations_valid(draft, evidence))
        citation["quote"] = citation["quote"].replace("\n", " ")
        self.assertFalse(EVAL.citations_valid(draft, evidence))
