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
    data: Any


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
