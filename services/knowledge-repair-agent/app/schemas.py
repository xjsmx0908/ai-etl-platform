from typing import Annotated, Any, Literal

from pydantic import BaseModel, ConfigDict, Field, StringConstraints, TypeAdapter

ToolName = Literal["search", "document", "probe"]
Disposition = Literal[
    "missing_authoritative_source",
    "awaiting_publication",
    "stale_reference",
    "knowledge_gap",
    "no_issue",
    "inconclusive",
]
ShortText = Annotated[str, StringConstraints(strip_whitespace=True, min_length=1, max_length=256)]
CaseText = Annotated[str, StringConstraints(strip_whitespace=True, min_length=1, max_length=2000)]
EvidenceID = Annotated[str, StringConstraints(min_length=1, max_length=128)]
Token = Annotated[str, StringConstraints(pattern=r"^[!-~]{1,1024}$")]


class StrictModel(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)


class DiagnosisRequest(StrictModel):
    question: CaseText
    space_id: ShortText
    tool_token: Token = Field(repr=False)
    expected_answer: CaseText | None = None


FeedbackDisposition = Literal["confirms", "corrects", "needs_review"]
EvidenceText = Annotated[str, StringConstraints(min_length=1, max_length=3000)]
OriginalAnswer = Annotated[str, StringConstraints(strip_whitespace=True, min_length=1, max_length=12000)]


class FeedbackEvidence(StrictModel):
    evidence_id: EvidenceID
    text: EvidenceText


class FeedbackDiagnosisRequest(StrictModel):
    question: CaseText
    report: Annotated[str, StringConstraints(strip_whitespace=True, max_length=2000)]
    original_answer: OriginalAnswer
    evidence: list[FeedbackEvidence] = Field(max_length=10)
    remaining_searches: int = Field(default=0, ge=0, le=1)


class FeedbackCitation(StrictModel):
    evidence_id: EvidenceID
    quote: EvidenceText


class FeedbackDiagnosis(StrictModel):
    disposition: FeedbackDisposition
    summary: CaseText
    citations: list[FeedbackCitation] = Field(max_length=5)
    follow_up_query: Annotated[str, StringConstraints(max_length=300)] = ""


class FeedbackModelDiagnosis(FeedbackDiagnosis):
    missing_requirements: list[ShortText] = Field(max_length=10)


class FeedbackDiagnosisResponse(FeedbackDiagnosis):
    corrected_answer: str


class Search(StrictModel):
    name: Literal["search"]
    query: Annotated[str, StringConstraints(strip_whitespace=True, min_length=1, max_length=1000)]


class Document(StrictModel):
    name: Literal["document"]
    document_id: ShortText


class Probe(StrictModel):
    name: Literal["probe"]


Tool = Annotated[Search | Document | Probe, Field(discriminator="name")]


class ToolEvidence(StrictModel):
    evidence_id: EvidenceID
    data: dict[str, Any]


class DocumentObservation(BaseModel):
    model_config = ConfigDict(strict=True)

    doc_id: ShortText
    publication_status: str = ""
    doc_status: str = ""
    published_version_id: str = ""
    published_generation_id: str = ""
    candidate_release_request_state: str = ""


class CitationObservation(BaseModel):
    model_config = ConfigDict(strict=True)

    doc_id: ShortText
    content: str
    document_version_id: str
    generation_id: str


class SearchObservation(BaseModel):
    model_config = ConfigDict(strict=True)

    hits: list[CitationObservation]
    registry_matches: list[DocumentObservation]


class ProbeObservation(BaseModel):
    model_config = ConfigDict(strict=True)

    answer: str
    refusal_reason: str = ""
    citations: list[CitationObservation]


class ToolTrace(StrictModel):
    name: ToolName
    evidence_id: EvidenceID


class Diagnosis(StrictModel):
    disposition: Disposition
    summary: CaseText
    recommendation: CaseText
    evidence_ids: list[EvidenceID] = Field(max_length=5)


class DiagnosisResponse(Diagnosis):
    tool_calls: list[ToolTrace] = Field(max_length=5)


class Investigate(StrictModel):
    action: Literal["tool"]
    tool: Tool


class Conclude(StrictModel):
    action: Literal["finish"]
    diagnosis: Diagnosis


Decision = Annotated[Investigate | Conclude, Field(discriminator="action")]
decision_adapter = TypeAdapter(Decision)
