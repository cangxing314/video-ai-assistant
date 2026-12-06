"""Generate the public OpenAPI contract."""
import argparse
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def obj(properties, required=()):
    return {'type': 'object', 'properties': properties, 'required': list(required), 'additionalProperties': False}


def ref(name):
    return {'$ref': '#/components/schemas/' + name}


ID = {'type': 'string', 'format': 'uuid'}
TEXT = {'type': 'string', 'minLength': 1}
TITLE = {'type': 'string', 'minLength': 1, 'maxLength': 255}
REVISION = {'type': 'integer', 'minimum': 1}
SOURCE_KIND = {'enum': ['video', 'subtitle']}
EVIDENCE_IDENTITY = {
    'video_id': ID, 'version_id': ID, 'evidence_id': ID, 'video_title': TITLE,
    'sha256': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'},
}
IMPORT_STATUSES = (
    'awaiting_upload', 'queued', 'running', 'retry_wait', 'succeeded',
    'failed', 'cancel_requested', 'cancelled',
)
BATCH_LIMIT = 10

schemas = {
    'Error': obj({'request_id': TEXT, 'error': obj({'code': TEXT, 'message': TEXT, 'details': {'type': 'object'}}, ['code', 'message'])}, ['request_id', 'error']),
    'Credentials': obj({'account': {'type': 'string', 'minLength': 3, 'maxLength': 191}, 'password': {'type': 'string', 'minLength': 8, 'maxLength': 128}}, ['account', 'password']),
    'Token': obj({'access_token': TEXT, 'token_type': {'const': 'Bearer'}, 'expires_in': {'type': 'integer', 'minimum': 1}}, ['access_token', 'token_type', 'expires_in']),
    'User': obj({'id': ID, 'account': TEXT}, ['id', 'account']),
    'UploadRequest': obj({'filename': TITLE, 'content_type': {'enum': ['video/mp4', 'application/x-subrip', 'text/vtt']}, 'size_bytes': {'type': 'integer', 'minimum': 1, 'maximum': 524288000}, 'sha256': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'}}, ['filename', 'content_type', 'size_bytes', 'sha256']),
    'Upload': obj({'id': ID, 'upload_url': {'type': 'string', 'format': 'uri'}, 'headers': {'type': 'object', 'additionalProperties': {'type': 'string'}}, 'expires_at': {'type': 'string', 'format': 'date-time'}}, ['id', 'upload_url', 'expires_at']),
    'ProcessingOptions': {
        'type': 'array', 'minItems': 1, 'uniqueItems': True,
        'items': {'enum': ['summary', 'key_points', 'chapters', 'illustrated_note', 'text_note', 'qa_index']},
    },
    'VideoCreate': obj({
        'upload_id': ID, 'title': TITLE, 'source_kind': SOURCE_KIND,
        'processing_options': ref('ProcessingOptions'),
    }, ['upload_id', 'title', 'source_kind']),
    'ProcessingOptionsAddition': obj({'processing_options': ref('ProcessingOptions')}, ['processing_options']),
    'CollectionCreate': obj({'title': TITLE}, ['title']),
    'CollectionUpdate': obj({'title': TITLE, 'revision': REVISION}, ['title', 'revision']),
    'Collection': obj({'id': ID, 'title': TITLE, 'revision': REVISION}, ['id', 'title', 'revision']),
    'CollectionItem': obj({
        'video_id': ID, 'position': {'type': 'integer', 'minimum': 1},
    }, ['video_id', 'position']),
    'CollectionMove': obj({
        'video_id': ID, 'before_video_id': {'type': ['string', 'null'], 'format': 'uuid'},
        'revision': REVISION,
    }, ['video_id', 'before_video_id', 'revision']),
    'ImportItemCreate': obj({
        'upload_id': ID, 'title': TITLE, 'source_kind': SOURCE_KIND,
        'processing_options': ref('ProcessingOptions'),
    }, ['upload_id', 'title', 'source_kind', 'processing_options']),
    'ImportBatchCreate': obj({
        'items': {'type': 'array', 'minItems': 1, 'maxItems': BATCH_LIMIT, 'items': ref('ImportItemCreate')},
    }, ['items']),
    'ImportItem': obj({
        'id': ID, 'upload_id': ID, 'title': TITLE, 'source_kind': SOURCE_KIND,
        'ordinal': {'type': 'integer', 'minimum': 1, 'maximum': BATCH_LIMIT},
        'processing_options': ref('ProcessingOptions'), 'status': {'enum': list(IMPORT_STATUSES)},
        'video_id': {'type': ['string', 'null'], 'format': 'uuid'},
        'version_id': {'type': ['string', 'null'], 'format': 'uuid'},
        'task_ids': {'type': 'array', 'items': ID, 'uniqueItems': True},
        'error_code': {'type': ['string', 'null']},
    }, [
        'id', 'upload_id', 'title', 'source_kind', 'ordinal', 'processing_options', 'status',
        'video_id', 'version_id', 'task_ids', 'error_code',
    ]),
    'ImportBatch': obj({
        'id': ID, 'collection_id': ID,
        'items': {'type': 'array', 'minItems': 1, 'maxItems': BATCH_LIMIT, 'items': ref('ImportItem')},
        'counts': obj(
            {status: {'type': 'integer', 'minimum': 0, 'maximum': BATCH_LIMIT} for status in IMPORT_STATUSES},
            IMPORT_STATUSES,
        ),
    }, ['id', 'collection_id', 'items', 'counts']),
    'ImportBatchSummary': obj({
        'id': ID, 'collection_id': ID, 'collection_title': TITLE, 'created_at': {'type': 'string', 'format': 'date-time'},
        'item_count': {'type': 'integer', 'minimum': 1, 'maximum': BATCH_LIMIT},
    }, ['id', 'collection_id', 'collection_title', 'created_at', 'item_count']),
    'LinkImportCreate': obj({
        'url': {'type': 'string', 'format': 'uri', 'maxLength': 2048,
                'pattern': r'^https?://(?:www\.)?bilibili\.com/video/(?:BV[a-zA-Z0-9]{10}|av[1-9][0-9]{0,18})/?(?:[?#].*)?$'},
        'processing_options': ref('ProcessingOptions'),
    }, ['url', 'processing_options']),
    'LinkImport': obj({
        'id': ID, 'source_url': {'type': 'string', 'format': 'uri'},
        'status': {'enum': ['downloading', 'succeeded', 'failed']}, 'title': {'type': ['string', 'null']},
        'video_id': {'type': ['string', 'null'], 'format': 'uuid'}, 'error_code': {'type': ['string', 'null']},
        'created_at': {'type': 'string', 'format': 'date-time'},
    }, ['id', 'source_url', 'status', 'title', 'video_id', 'error_code', 'created_at']),
    'VideoTranscript': obj({
        'version_id': ID,
        'status': {'enum': ['pending', 'available', 'unavailable', 'failed', 'cancelled']},
        'segment_count': {'type': 'integer', 'minimum': 0},
        'source': {'enum': ['subtitle_file', 'embedded_subtitle', 'platform_subtitle', 'asr']},
        'language': TEXT,
        'languages': {'type': 'array', 'minItems': 2, 'uniqueItems': True, 'items': TEXT},
        'model': TEXT,
        'reason': TEXT,
    }, ['version_id', 'status', 'segment_count']),
    'VideoSummary': obj({
        'version_id': ID,
        'input_key': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'},
        'model': TEXT,
        'prompt_revision': REVISION,
        'segment_count': {'type': 'integer', 'minimum': 1},
        'summary': TEXT,
    }, ['version_id', 'input_key', 'model', 'prompt_revision', 'segment_count', 'summary']),
    'TranscriptSegment': obj({
        'id': ID,
        'ordinal': {'type': 'integer', 'minimum': 0, 'maximum': 4294967295},
        'start_ms': {'type': 'integer', 'minimum': 0},
        'end_ms': {'type': 'integer', 'minimum': 1},
        'text': {'type': 'string'},
    }, ['id', 'ordinal', 'start_ms', 'end_ms', 'text']),
    'TranscriptPage': obj({
        'version_id': ID,
        'items': {'type': 'array', 'maxItems': 100, 'items': ref('TranscriptSegment')},
        'next_cursor': {'type': ['string', 'null']},
    }, ['version_id', 'items', 'next_cursor']),
    'ChapterPoint': obj({'segment_id': ID, 'text': TEXT}, ['segment_id', 'text']),
    'Chapter': obj({
        'id': ID, 'title': TEXT, 'start_ms': {'type': 'integer', 'minimum': 0},
        'end_ms': {'type': 'integer', 'minimum': 1},
        'key_points': {'type': 'array', 'minItems': 1, 'maxItems': 3, 'items': ref('ChapterPoint')},
    }, ['id', 'title', 'start_ms', 'end_ms', 'key_points']),
    'ChapterOutline': obj({
        'version_id': ID, 'generator': TEXT, 'items': {'type': 'array', 'minItems': 1, 'items': ref('Chapter')},
    }, ['version_id', 'generator', 'items']),
    'PlaybackGrant': obj({
        'version_id': ID, 'url': {'type': 'string', 'format': 'uri-reference'},
        'expires_at': {'type': 'string', 'format': 'date-time'},
    }, ['version_id', 'url', 'expires_at']),
    'ProgressReady': obj({'version_id': ID}, ['version_id']),
    'FrameRequest': obj({'version_id': ID, 'at_ms': {'type': 'integer', 'minimum': 0}}, ['version_id', 'at_ms']),
    'VideoFrame': obj({
        'id': ID, 'version_id': ID, 'timestamp_us': {'type': 'integer', 'minimum': 0},
        'sha256': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'},
        'width': {'type': 'integer', 'minimum': 1, 'maximum': 1280},
        'height': {'type': 'integer', 'minimum': 1, 'maximum': 720},
    }, ['id', 'version_id', 'timestamp_us', 'sha256', 'width', 'height']),
    'FramePage': obj({
        'version_id': ID, 'items': {'type': 'array', 'maxItems': 20, 'items': ref('VideoFrame')},
    }, ['version_id', 'items']),
    'ChapterFrame': {
        'oneOf': [
            obj({'chapter_id': ID, 'frame': ref('VideoFrame')}, ['chapter_id', 'frame']),
            obj({'chapter_id': ID, 'reason': {'enum': ['sampling_limit', 'no_frame', 'near_duplicate']}}, ['chapter_id', 'reason']),
        ],
    },
    'ChapterFrames': obj({
        'version_id': ID, 'generator': TEXT, 'items': {'type': 'array', 'minItems': 1, 'items': ref('ChapterFrame')},
    }, ['version_id', 'generator', 'items']),
    'FrameAnalysisRequest': obj({
        'version_id': ID, 'kind': {'enum': ['ocr', 'describe']},
    }, ['version_id', 'kind']),
    'FrameAnalysisResult': obj({
        'model': TEXT, 'prompt_revision': REVISION, 'text': {'type': 'string'}, 'uncertain': {'type': 'boolean'},
    }, ['model', 'prompt_revision', 'text', 'uncertain']),
    'FrameAnalysis': obj({
        'task_id': ID, 'kind': {'enum': ['ocr', 'describe']},
        'status': {'enum': ['queued', 'running', 'retry_wait', 'succeeded', 'failed', 'cancel_requested', 'cancelled']},
        'error_code': TEXT, 'result': ref('FrameAnalysisResult'),
    }, ['task_id', 'kind', 'status']),
    'FrameAnalysisPage': obj({
        'version_id': ID, 'frame_id': ID, 'timestamp_us': {'type': 'integer', 'minimum': 0},
        'items': {'type': 'array', 'maxItems': 2, 'items': ref('FrameAnalysis')},
    }, ['version_id', 'frame_id', 'timestamp_us', 'items']),
    'IllustratedNoteTranscriptEvidence': obj({
        'id': ID, 'modality': {'const': 'transcript'},
        'start_ms': {'type': 'integer', 'minimum': 0}, 'end_ms': {'type': 'integer', 'minimum': 1},
    }, ['id', 'modality', 'start_ms', 'end_ms']),
    'IllustratedNoteFrameEvidence': obj({
        'id': ID, 'modality': {'const': 'frame'}, 'timestamp_us': {'type': 'integer', 'minimum': 0},
    }, ['id', 'modality', 'timestamp_us']),
    'IllustratedNoteBlock': {
        'oneOf': [
            obj({'id': ID, 'kind': {'const': 'excerpt'}, 'text': TEXT, 'evidence': ref('IllustratedNoteTranscriptEvidence')},
                ['id', 'kind', 'text', 'evidence']),
            obj({'id': ID, 'kind': {'const': 'image'}, 'evidence': ref('IllustratedNoteFrameEvidence')},
                ['id', 'kind', 'evidence']),
        ],
    },
    'IllustratedNoteChapter': obj({
        'id': ID, 'title': TEXT, 'start_ms': {'type': 'integer', 'minimum': 0},
        'end_ms': {'type': 'integer', 'minimum': 1},
        'blocks': {'type': 'array', 'minItems': 1, 'items': ref('IllustratedNoteBlock')},
        'visual_reason': {'enum': ['sampling_limit', 'no_frame', 'near_duplicate']},
    }, ['id', 'title', 'start_ms', 'end_ms', 'blocks']),
    'IllustratedNote': obj({
        'id': ID, 'version_id': ID, 'generator': TEXT, 'title': TEXT, 'revision': REVISION,
        'chapters': {'type': 'array', 'minItems': 1, 'items': ref('IllustratedNoteChapter')},
    }, ['id', 'version_id', 'generator', 'title', 'revision', 'chapters']),
    'ProductState': obj({
        'status': {'enum': ['available', 'pending', 'waiting', 'queued', 'running', 'retry_wait',
                            'cancel_requested', 'failed', 'cancelled', 'unavailable', 'not_selected', 'planned', 'stale']},
        'reason': TEXT, 'dependency_reason': TEXT, 'task_id': ID,
    }, ['status']),
    'PlannedStage': obj({
        'stage': TEXT,
        'depends_on': {'type': 'array', 'minItems': 1, 'uniqueItems': True, 'items': TEXT},
        'requires': {'type': 'array', 'minItems': 1, 'uniqueItems': True, 'items': {'enum': ['transcript', 'video']}},
    }, ['stage']),
    'ProcessingPlan': obj({
        'revision': REVISION,
        'stages': {'type': 'array', 'minItems': 1, 'items': ref('PlannedStage')},
    }, ['revision', 'stages']),
    'Video': obj({
        'id': ID, 'title': TEXT, 'source_kind': SOURCE_KIND,
        'active_version_id': {'type': ['string', 'null'], 'format': 'uuid'}, 'status': TEXT,
        'capabilities': {'type': 'array', 'items': {'enum': ['text_search', 'text_qa', 'visual_qa', 'visual_search', 'playback']}},
        'task_ids': {'type': 'array', 'items': ID, 'uniqueItems': True},
        'transcript': ref('VideoTranscript'),
        'processing_plan': ref('ProcessingPlan'),
        'duration_ms': {'type': 'integer', 'minimum': 1},
        'products': obj({name: ref('ProductState') for name in (
            'playback', 'transcript', 'chapters', 'summary', 'key_points', 'qa_index', 'visual_evidence', 'illustrated_note',
        )}, ['playback', 'transcript', 'chapters', 'summary', 'key_points', 'qa_index', 'visual_evidence', 'illustrated_note']),
    }, ['id', 'title', 'source_kind', 'status', 'capabilities', 'task_ids']),
    'Version': obj({'id': ID, 'revision': {'type': 'integer', 'minimum': 1}, 'status': TEXT, 'index_builds': {'type': 'array', 'items': {'type': 'object'}}}, ['id', 'revision', 'status', 'index_builds']),
    'Task': obj({'id': ID, 'stage': TEXT, 'status': {'enum': ['queued', 'running', 'retry_wait', 'succeeded', 'failed', 'cancel_requested', 'cancelled']}, 'attempt_count': {'type': 'integer', 'minimum': 0}, 'error_code': {'type': ['string', 'null']}, 'cancel_requested': {'type': 'boolean'}}, ['id', 'stage', 'status', 'attempt_count', 'cancel_requested']),
    'ConversationCreate': obj({'version_id': ID}, ['version_id']),
    'Conversation': obj({'id': ID, 'video_id': ID, 'version_id': ID}, ['id', 'video_id', 'version_id']),
    'CollectionConversationCreate': obj({'revision': REVISION}, ['revision']),
    'CollectionConversationMember': obj({
        'video_id': ID, 'version_id': {'type': ['string', 'null'], 'format': 'uuid'}, 'position': REVISION,
        'qa_index_status': {'enum': ['ready', 'no_version', 'no_published_index']},
    }, ['video_id', 'version_id', 'position', 'qa_index_status']),
    'CollectionConversation': obj({
        'id': ID, 'scope_type': {'const': 'collection'}, 'collection_id': ID, 'collection_revision': REVISION,
        'current_collection_revision': REVISION, 'scope_changed': {'type': 'boolean'},
        'snapshot_member_count': {'type': 'integer', 'minimum': 0},
        'inaccessible_member_count': {'type': 'integer', 'minimum': 0},
        'ready_member_count': {'type': 'integer', 'minimum': 0},
        'unready_member_count': {'type': 'integer', 'minimum': 0},
        'members': {'type': 'array', 'items': ref('CollectionConversationMember')},
    }, ['id', 'scope_type', 'collection_id', 'collection_revision', 'current_collection_revision',
        'scope_changed', 'snapshot_member_count', 'inaccessible_member_count', 'ready_member_count', 'unready_member_count', 'members']),
    'ConversationScope': {'oneOf': [ref('Conversation'), ref('CollectionConversation')]},
    'MessageCreate': obj({'content': {'type': 'string', 'minLength': 1, 'maxLength': 8000},
                          'playback_ms': {'type': 'integer', 'minimum': 0}, 'video_id': ID,
                          'web_enabled': {'type': 'boolean', 'default': False}}, ['content']),
    'Message': obj({'id': ID, 'seq': {'type': 'integer', 'minimum': 1}, 'role': {'enum': ['user', 'assistant']}, 'content': {'type': 'string'}, 'status': TEXT, 'run_id': ID}, ['id', 'seq', 'role', 'content', 'status', 'run_id']),
    'AnalysisCreate': obj({'version_id': ID, 'kind': {'enum': ['visual_analysis', 'note']}, 'instruction': {'type': 'string', 'maxLength': 8000}}, ['version_id', 'kind']),
    'RunAccepted': obj({'run_id': ID, 'status': {'enum': ['queued', 'running', 'succeeded', 'partially_succeeded', 'failed',
                                                       'cancel_requested', 'cancelled', 'retry_wait', 'timed_out']},
                        'events_url': TEXT}, ['run_id', 'status', 'events_url']),
    'Evidence': obj({'video_id': ID, 'version_id': ID, 'evidence_id': ID, 'start_ms': {'type': 'integer', 'minimum': 0}, 'end_ms': {'type': 'integer', 'minimum': 1}, 'modality': {'enum': ['transcript', 'visual']}, 'excerpt': {'type': 'string'}}, ['video_id', 'version_id', 'evidence_id', 'start_ms', 'end_ms', 'modality']),
    'OriginalTranscriptEvidence': obj({
        **EVIDENCE_IDENTITY, 'kind': {'const': 'transcript'}, 'text': {'type': 'string'},
        'start_ms': {'type': 'integer', 'minimum': 0}, 'end_ms': {'type': 'integer', 'minimum': 1},
    }, [*EVIDENCE_IDENTITY, 'kind', 'text', 'start_ms', 'end_ms']),
    'OriginalFrameEvidence': obj({
        **EVIDENCE_IDENTITY, 'kind': {'const': 'frame'}, 'timestamp_us': {'type': 'integer', 'minimum': 0},
        'width': {'type': 'integer', 'minimum': 1}, 'height': {'type': 'integer', 'minimum': 1},
        'image_url': {'type': 'string', 'format': 'uri-reference'},
    }, [*EVIDENCE_IDENTITY, 'kind', 'timestamp_us', 'width', 'height', 'image_url']),
    'SourceEvidence': {'oneOf': [ref('OriginalTranscriptEvidence'), ref('OriginalFrameEvidence')]},
    'WebSource': obj({
        'kind': {'const': 'web'}, 'run_id': ID, 'source_id': ID,
        'url': {'type': 'string', 'pattern': '^[Hh][Tt][Tt][Pp][Ss]?://', 'maxLength': 2048},
        'title': {'type': 'string', 'maxLength': 512},
        'excerpt': {'type': 'string', 'minLength': 1, 'maxLength': 4096},
        'fetched_at': {'type': 'string', 'format': 'date-time'},
    }, ['kind', 'run_id', 'source_id', 'url', 'title', 'excerpt', 'fetched_at']),
    'ChatRunEvidence': {'oneOf': [ref('SourceEvidence'), ref('WebSource')]},
    'ChatAnswerSource': obj({'kind': {'enum': ['transcript', 'web']}, 'id': ID}, ['kind', 'id']),
    'ChatAnswerClaim': obj({
        'text': {'type': 'string', 'minLength': 1, 'maxLength': 2000},
        'sources': {'type': 'array', 'items': ref('ChatAnswerSource'), 'minItems': 1, 'maxItems': 9},
    }, ['text', 'sources']),
    'ChatTranscriptContext': obj({
        'kind': {'const': 'transcript'}, 'video_id': ID, 'video_title': TEXT, 'version_id': ID,
        'evidence_id': ID, 'start_ms': {'type': 'integer', 'minimum': 0},
        'end_ms': {'type': 'integer', 'minimum': 1}, 'text': TEXT, 'evidence_url': TEXT,
    }, ['kind', 'video_id', 'video_title', 'version_id', 'evidence_id', 'start_ms', 'end_ms', 'text', 'evidence_url']),
    'ChatRunAdditions': obj({
        'web_status': {'enum': ['disabled', 'skipped', 'unavailable', 'no_results', 'failed', 'partial', 'completed']},
        'web_grounded': {'type': 'array', 'items': ref('WebSource'), 'minItems': 1, 'maxItems': 3},
        'supplement_status': {'enum': ['unavailable', 'skipped', 'quota_limited', 'failed', 'completed', 'insufficient_evidence']},
        'supplementary_explanation': {'type': 'string', 'minLength': 1, 'maxLength': 2000},
        'answer_sources': {
            'type': 'array', 'minItems': 1, 'maxItems': 12,
            'items': ref('ChatAnswerSource'),
        },
        'claims': {'type': 'array', 'items': ref('ChatAnswerClaim'), 'minItems': 1, 'maxItems': 3},
        'transcript_context': {'type': 'array', 'items': ref('ChatTranscriptContext'), 'minItems': 1, 'maxItems': 12},
    }, ['web_status', 'supplement_status']),
    'UsageTotals': obj({
        'calls': {'type': 'integer', 'minimum': 1}, 'tokens': {'type': 'integer', 'minimum': 0},
    }, ['calls', 'tokens']),
    'ChatRunUsage': obj({status: ref('UsageTotals') for status in ('actual', 'estimated', 'unknown', 'reserved')}, []),
    'Run': obj({'id': ID, 'kind': TEXT, 'status': {'enum': ['queued', 'running', 'retry_wait', 'cancel_requested', 'succeeded', 'partially_succeeded', 'failed', 'cancelled', 'timed_out']}, 'result': {'type': ['object', 'null']}, 'usage': {'type': 'object'}, 'evidence': {'type': 'array'}, 'web_enabled': {'type': 'boolean'}}, ['id', 'kind', 'status', 'evidence']),
    'SearchRequest': obj({'query': {'type': 'string', 'minLength': 1, 'maxLength': 2000}, 'video_ids': {'type': 'array', 'items': ID, 'maxItems': 50}, 'modality': {'enum': ['transcript', 'visual'], 'default': 'transcript'}, 'limit': {'type': 'integer', 'minimum': 1, 'maximum': 50, 'default': 10}}, ['query']),
    'SearchResponse': obj({'items': {'type': 'array', 'items': ref('Evidence')}, 'incomplete': {'type': 'boolean'}}, ['items', 'incomplete']),
    'EditableNoteChapter': obj({
        'id': ID, 'title': TEXT, 'body_markdown': {'type': 'string', 'maxLength': 200000},
    }, ['id', 'title', 'body_markdown']),
    'NoteAnswerAttachment': obj({
        'run_id': ID, 'added_revision': REVISION, 'question': TEXT,
        'answer': {'type': 'object', 'required': ['run_id', 'evidence', 'answer'],
                   'properties': {'run_id': ID, 'additions': ref('ChatRunAdditions')}},
    }, ['run_id', 'added_revision', 'question', 'answer']),
    'Note': obj({
        'id': ID, 'video_id': ID, 'version_id': ID, 'title': TEXT, 'revision': REVISION,
        'body_markdown': {'type': 'string', 'maxLength': 200000},
        'evidence': {'type': 'array', 'items': {'oneOf': [ref('IllustratedNoteTranscriptEvidence'), ref('IllustratedNoteFrameEvidence')]}},
        'chapters': {'type': 'array', 'items': ref('EditableNoteChapter')},
        'answers': {'type': 'array', 'items': ref('NoteAnswerAttachment')},
    }, ['id', 'video_id', 'version_id', 'title', 'body_markdown', 'revision', 'evidence', 'chapters', 'answers']),
    'NoteUpdate': obj({'title': {'type': 'string', 'minLength': 1, 'maxLength': 255}, 'body_markdown': {'type': 'string', 'maxLength': 200000}, 'revision': {'type': 'integer', 'minimum': 1}}, ['title', 'body_markdown', 'revision']),
    'NoteRevision': obj({'revision': REVISION}, ['revision']),
    'NoteProposalCreate': obj({
        'kind': {'enum': ['rewrite_selection', 'regenerate_chapter']}, 'chapter_id': ID, 'revision': REVISION,
        'start_offset': {'type': 'integer', 'minimum': 0}, 'end_offset': {'type': 'integer', 'minimum': 1},
        'instruction': {'type': 'string', 'maxLength': 1000},
    }, ['kind', 'chapter_id', 'revision']),
    'NoteProposal': obj({
        'id': ID, 'note_id': ID, 'kind': {'enum': ['rewrite_selection', 'regenerate_chapter']}, 'chapter_id': ID,
        'base_revision': REVISION, 'status': {'enum': ['generating', 'ready', 'failed', 'applied']},
        'start_offset': {'type': 'integer', 'minimum': 0}, 'end_offset': {'type': 'integer', 'minimum': 0},
        'original_markdown': {'type': 'string'}, 'replacement_markdown': {'type': 'string'},
        'source_type': {'enum': ['source_grounded', 'supplementary_explanation']},
        'error_code': TEXT, 'applied_revision': REVISION,
    }, ['id', 'note_id', 'kind', 'chapter_id', 'base_revision', 'status', 'start_offset', 'end_offset',
        'original_markdown', 'replacement_markdown', 'source_type']),
    'DatasetImport': obj({
        'name': {'type': 'string', 'minLength': 1, 'maxLength': 191},
        'assets': {'type': 'object', 'additionalProperties': ID},
        'cases': {'type': 'array', 'minItems': 1, 'maxItems': 1000, 'items': ref('EvaluationCase')},
    }, ['name', 'cases']),
    'DatasetVersion': obj({
        'dataset_id': ID, 'version_id': ID, 'name': TEXT, 'revision': REVISION, 'case_count': REVISION,
        'sha256': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'}, 'created_at': {'type': 'string', 'format': 'date-time'},
    }, ['dataset_id', 'version_id', 'name', 'revision', 'case_count', 'sha256', 'created_at']),
    'ExperimentCreate': obj({
        'dataset_version_id': ID, 'agent_mode': {'enum': ['single', 'fixed', 'multi']},
        'split': {'enum': ['development', 'holdout', 'all'], 'default': 'development'},
        'visual_enabled': {'type': 'boolean', 'default': False}, 'web_enabled': {'type': 'boolean', 'default': False},
    }, ['dataset_version_id', 'agent_mode']),
    'Experiment': obj({
        'id': ID, 'dataset_version_id': ID, 'created_at': {'type': 'string', 'format': 'date-time'},
        'status': {'enum': ['queued', 'running', 'succeeded', 'cancelled', 'completed_with_failures']},
        'counts': {'type': 'object', 'additionalProperties': {'type': 'integer', 'minimum': 0}},
        'config_snapshot': {'type': 'object'},
    }, ['id', 'dataset_version_id', 'created_at', 'status', 'counts', 'config_snapshot']),
    'EvaluationHumanScore': obj({
        'correct': {'type': 'boolean'}, 'evidence_supported': {'type': 'boolean'},
        'notes': {'type': 'string', 'maxLength': 4000},
    }, ['correct', 'evidence_supported']),
    'EvaluationProfile': obj({
        'enabled': {'type': 'boolean'}, 'runtime': {'type': 'object'},
    }, ['enabled', 'runtime']),
}
schemas['ImportItem']['oneOf'] = [
    {'properties': {
        'video_id': ID, 'version_id': ID, 'status': {'not': {'const': 'awaiting_upload'}},
    }},
    {'properties': {
        'video_id': {'type': 'null'}, 'version_id': {'type': 'null'}, 'task_ids': {'maxItems': 0},
        'status': {'enum': ['awaiting_upload', 'failed', 'cancelled']},
    }},
]
schemas['UploadRequest']['allOf'] = [{
    'if': {'properties': {'content_type': {'enum': ['application/x-subrip', 'text/vtt']}}},
    'then': {'properties': {'size_bytes': {'maximum': 10485760}}},
}]
schemas['Run']['allOf'] = [{
    'if': {'properties': {'kind': {'const': 'chat'}}},
    'then': {'properties': {
        'evidence': {'items': ref('ChatRunEvidence')}, 'usage': ref('ChatRunUsage'),
        'result': {'properties': {'additions': ref('ChatRunAdditions')}},
    }},
    'else': {'properties': {'evidence': {'items': ref('Evidence')}}},
}]
schemas['MessageCreate']['dependentRequired'] = {'video_id': ['playback_ms']}
schemas['NoteProposalCreate']['allOf'] = [{
    'if': {'properties': {'kind': {'const': 'rewrite_selection'}}},
    'then': {'required': ['start_offset', 'end_offset']},
    'else': {'properties': {'start_offset': False, 'end_offset': False}},
}]
paths = {}


def page(name):
    return obj({'items': {'type': 'array', 'items': ref(name)}, 'next_cursor': {'type': ['string', 'null']}}, ['items', 'next_cursor'])


def operation(path, method, name, tag, response=None, body=None, status=200, idempotent=False, public=False, description=''):
    parameters = []
    for part in path.split('/'):
        if part.startswith('{'):
            parameters.append({'name': part[1:-1], 'in': 'path', 'required': True, 'schema': ID})
    if idempotent:
        parameters.append({'name': 'Idempotency-Key', 'in': 'header', 'required': True, 'schema': {'type': 'string', 'minLength': 1, 'maxLength': 191, 'pattern': '^[!-~]+$'}})
    if method == 'get' and status == 200 and name.startswith('list'):
        parameters += [{'name': 'cursor', 'in': 'query', 'schema': {'type': 'string'}}, {'name': 'limit', 'in': 'query', 'schema': {'type': 'integer', 'minimum': 1, 'maximum': 100, 'default': 20}}]
    result = {'description': 'Success'}
    if response:
        result['content'] = {'application/json': {'schema': ref(response)}}
    entry = {'operationId': name, 'tags': [tag], 'summary': name, 'description': description, 'responses': {str(status): result, 'default': {'description': 'Error; see docs/api-contract.md for stable error codes.', 'content': {'application/json': {'schema': ref('Error')}}}}}
    if parameters:
        entry['parameters'] = parameters
    if body:
        entry['requestBody'] = {'required': True, 'content': {'application/json': {'schema': ref(body)}}}
    if public:
        entry['security'] = []
    paths.setdefault(path, {})[method] = entry
    return entry


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--check', action='store_true', help='check the committed contract without writing it')
    args = parser.parse_args()
    schemas.update({'VideoPage': page('Video'), 'VersionPage': page('Version'), 'MessagePage': page('Message'),
                    'ExperimentPage': page('Experiment'), 'EvaluationDatasetPage': page('DatasetVersion')})
    eval_case = json.loads((ROOT / 'contracts/eval-case.schema.json').read_text('utf-8'))
    eval_case.pop('$schema')
    schemas['EvaluationCase'] = eval_case
    schemas['EvaluationReport'] = obj({
        **schemas['Experiment']['properties'],
        'results': {'type': 'array', 'items': {
            'type': 'object',
            'required': ['id', 'run_id', 'case', 'material', 'status', 'error_code', 'queue_ms', 'execution_ms', 'attempts'],
            'properties': {'id': ID, 'run_id': ID, 'case': ref('EvaluationCase'), 'material': {'type': 'object'},
                           'status': TEXT, 'error_code': {'type': ['string', 'null']},
                           'queue_ms': {'type': ['integer', 'null'], 'minimum': 0},
                           'execution_ms': {'type': ['integer', 'null'], 'minimum': 0},
                           'attempts': {'type': 'array', 'items': {'type': 'object'}}},
        }},
        'metrics': {'type': 'object', 'required': ['total', 'reviewed', 'coverage_scored', 'tool_calls', 'model_calls']},
    }, [*schemas['Experiment']['required'], 'results', 'metrics'])
    schemas['EvaluationComparison'] = obj({
        'reports': {'type': 'array', 'minItems': 2, 'maxItems': 4, 'items': ref('EvaluationReport')},
        'controlled': {'type': 'boolean'}, 'differences': {'type': 'array', 'items': TEXT},
    }, ['reports', 'controlled', 'differences'])
    schemas.update({'CollectionPage': page('Collection'), 'CollectionItemPage': page('CollectionItem')})
    schemas['ImportBatchSummaryPage'] = page('ImportBatchSummary')
    schemas['LinkImportPage'] = obj({
        **page('LinkImport')['properties'], 'enabled': {'type': 'boolean'},
    }, ['items', 'next_cursor', 'enabled'])
    schemas['HistoryTask'] = obj({
        **schemas['Task']['properties'], 'video_id': ID, 'version_id': ID, 'video_title': TITLE,
        'created_at': {'type': 'string', 'format': 'date-time'},
    }, [*schemas['Task']['required'], 'error_code', 'video_id', 'version_id', 'video_title', 'created_at'])
    schemas['HistoryTaskPage'] = page('HistoryTask')
    schemas['TaskAttemptHistory'] = obj({
        'items': {'type': 'array', 'items': obj({
            'attempt_no': REVISION, 'status': TEXT, 'error_code': {'type': ['string', 'null']},
            'started_at': {'type': 'string', 'format': 'date-time'},
            'finished_at': {'type': ['string', 'null'], 'format': 'date-time'},
        }, ['attempt_no', 'status', 'error_code', 'started_at', 'finished_at'])},
    }, ['items'])
    schemas['Health'] = obj({'status': {'const': 'ok'}}, ['status'])
    routes = [
        ('/auth/register', 'post', 'register', 'auth', 'User', 'Credentials', 201, False, True),
        ('/auth/login', 'post', 'login', 'auth', 'Token', 'Credentials', 200, False, True),
        ('/uploads', 'post', 'createUpload', 'assets', 'Upload', 'UploadRequest', 201, True),
        ('/videos', 'post', 'createVideo', 'assets', 'Video', 'VideoCreate', 202, True),
        ('/videos', 'get', 'listVideos', 'assets', 'VideoPage'),
        ('/videos/{video_id}', 'get', 'getVideo', 'assets', 'Video'),
        ('/videos/{video_id}', 'delete', 'deleteVideo', 'assets', None, None, 204),
        ('/videos/{video_id}/versions', 'get', 'listVersions', 'data', 'VersionPage'),
        ('/tasks/{task_id}', 'get', 'getTask', 'tasks', 'Task'),
        ('/tasks/{task_id}/retry', 'post', 'retryTask', 'tasks', 'Task', None, 202, True),
        ('/tasks/{task_id}/cancel', 'post', 'cancelTask', 'tasks', 'Task', None, 202),
        ('/videos/{video_id}/conversations', 'post', 'createConversation', 'chat', 'Conversation', 'ConversationCreate', 201, True),
        ('/collections/{collection_id}/conversations', 'post', 'createCollectionConversation', 'chat',
         'CollectionConversation', 'CollectionConversationCreate', 201, True),
        ('/conversations/{conversation_id}', 'get', 'getConversation', 'chat', 'ConversationScope'),
        ('/conversations/{conversation_id}/messages', 'get', 'listMessages', 'chat', 'MessagePage'),
        ('/conversations/{conversation_id}/messages', 'post', 'askVideo', 'chat', 'RunAccepted', 'MessageCreate', 202, True),
        ('/videos/{video_id}/analyses', 'post', 'createAnalysis', 'analysis', 'RunAccepted', 'AnalysisCreate', 202, True),
        ('/runs/{run_id}', 'get', 'getRun', 'runs', 'Run'),
        ('/runs/{run_id}/cancel', 'post', 'cancelRun', 'runs', 'Run', None, 202),
        ('/search', 'post', 'searchAssets', 'search', 'SearchResponse', 'SearchRequest'),
        ('/notes/{note_id}', 'get', 'getNote', 'notes', 'Note'),
        ('/notes/{note_id}', 'patch', 'saveNote', 'notes', 'Note', 'NoteUpdate'),
        ('/notes/{note_id}/proposals', 'post', 'createNoteProposal', 'notes', 'NoteProposal', 'NoteProposalCreate', 201, True),
        ('/notes/{note_id}/proposals/{proposal_id}', 'get', 'getNoteProposal', 'notes', 'NoteProposal'),
        ('/notes/{note_id}/proposals/{proposal_id}/apply', 'post', 'applyNoteProposal', 'notes', 'Note', 'NoteRevision'),
        ('/notes/{note_id}/answers/{run_id}', 'put', 'attachNoteAnswer', 'notes', 'Note', 'NoteRevision'),
        ('/eval/datasets/import', 'post', 'importDataset', 'evaluation', 'DatasetVersion', 'DatasetImport', 201, True),
        ('/eval/datasets', 'get', 'listEvaluationDatasets', 'evaluation', 'EvaluationDatasetPage'),
        ('/eval/profile', 'get', 'getEvaluationProfile', 'evaluation', 'EvaluationProfile'),
        ('/eval/experiments', 'post', 'createExperiment', 'evaluation', 'Experiment', 'ExperimentCreate', 202, True),
        ('/eval/experiments', 'get', 'listExperiments', 'evaluation', 'ExperimentPage'),
        ('/eval/experiments/{experiment_id}', 'get', 'getExperiment', 'evaluation', 'EvaluationReport'),
        ('/eval/experiments/{experiment_id}/cancel', 'post', 'cancelExperiment', 'evaluation', 'Experiment', None, 202),
        ('/eval/experiments/{experiment_id}/results/{result_id}/review', 'put', 'reviewEvaluationResult', 'evaluation', None, 'EvaluationHumanScore', 204),
    ]
    for route in routes:
        operation('/api/v1' + route[0], *route[1:])
    workspace = '/api/v1/videos/{video_id}'
    paths[workspace]['delete']['description'] = (
        'Tombstone an owned video and durably queue cleanup. Repeated deletion of the same owned video returns 204.'
    )
    no_store = {'Cache-Control': {'schema': {'type': 'string', 'const': 'no-store'}}}
    for suffix, name, tag, schema, description in (
        ('/import-batches', 'listImportBatches', 'imports', 'ImportBatchSummaryPage', 'Read recent owned import batches.'),
        ('/tasks', 'listTaskHistory', 'tasks', 'HistoryTaskPage', 'Read owned processing stages, newest first.'),
        ('/link-imports', 'listLinkImports', 'imports', 'LinkImportPage', 'Read persisted video link import outcomes.'),
        ('/uploads/{upload_id}', 'resumeUpload', 'imports', 'Upload', 'Read the existing grant for an unexpired, unconfirmed upload.'),
        ('/tasks/{task_id}/attempts', 'getTaskAttemptHistory', 'tasks', 'TaskAttemptHistory', 'Read earlier attempts of an accessible stage, newest first.'),
    ):
        entry = operation('/api/v1' + suffix, 'get', name, tag, schema, description=description)
        entry['responses']['200']['headers'] = no_store
        for parameter in entry.get('parameters', []):
            if parameter['name'] == 'cursor':
                parameter['schema'] = ID
    paths['/api/v1/tasks']['get']['parameters'].extend([
        {'name': 'version_id', 'in': 'query', 'schema': ID},
        {'name': 'batch_id', 'in': 'query', 'schema': ID},
        {'name': 'status', 'in': 'query', 'schema': schemas['Task']['properties']['status']},
    ])
    link = operation('/api/v1/link-imports', 'post', 'importBilibiliVideo', 'imports', 'LinkImport', 'LinkImportCreate',
                     202, idempotent=True, description='Import a public Bilibili or YouTube video and persist the outcome.')
    link['responses']['202']['headers'] = no_store
    note_path = '/api/v1/notes/{note_id}'
    for path, operations in paths.items():
        if path.startswith(note_path):
            for operation_entry in operations.values():
                for success, reply in operation_entry['responses'].items():
                    if success in ('200', '201'):
                        reply['headers'] = no_store
                operation_entry['responses']['404'] = {'description': 'The requested note, proposal or source is inaccessible.',
                                                       'content': {'application/json': {'schema': ref('Error')}}}
                if 'requestBody' in operation_entry:
                    operation_entry['responses']['409'] = {'description': 'The revision changed, proposal is unavailable, or the key belongs to a different request.',
                                                           'content': {'application/json': {'schema': ref('Error')}}}
    paths[note_path + '/proposals']['post']['responses']['503'] = {
        'description': 'This proposal requires a configured text model.',
        'content': {'application/json': {'schema': ref('Error')}},
    }
    paths[workspace]['get']['responses']['200']['headers'] = no_store
    conversation_create = paths[workspace + '/conversations']['post']
    conversation_create['description'] = 'Create a single-video conversation pinned to the requested current version. An identical replay returns its saved scope.'
    conversation_create['responses']['201']['headers'] = no_store
    conversation_create['responses']['409'] = {
        'description': 'The requested version is no longer current or the idempotency key belongs to a different scope.',
        'content': {'application/json': {'schema': ref('Error')}},
    }
    collection_conversation = paths['/api/v1/collections/{collection_id}/conversations']['post']
    collection_conversation['description'] = 'Capture current collection membership, ordering, and video versions at the requested revision.'
    collection_conversation['responses']['201']['headers'] = no_store
    collection_conversation['responses']['409'] = {
        'description': 'The collection revision has changed or the idempotency key belongs to a different scope.',
        'content': {'application/json': {'schema': ref('Error')}},
    }
    conversation = '/api/v1/conversations/{conversation_id}'
    chat_messages = paths[conversation + '/messages']
    chat_messages['get']['responses']['200']['headers'] = no_store
    ask = chat_messages['post']
    ask['description'] = 'Queue a question with its frozen scope and web setting. Web access defaults to off. A matching replay returns the same run and its current status.'
    ask['responses']['202']['headers'] = no_store
    for code, description in (
        ('404', 'The conversation is inaccessible.'),
        ('409', 'The saved scope changed, another run is active, or the idempotency key was reused with different input.'),
        ('503', 'The Agent service is not configured.'),
    ):
        ask['responses'][code] = {'description': description, 'content': {'application/json': {'schema': ref('Error')}}}
    run_read = paths['/api/v1/runs/{run_id}']['get']
    run_read['responses']['200']['headers'] = no_store
    run_read['responses']['404'] = {'description': 'The run or its saved evidence is inaccessible.',
                                   'content': {'application/json': {'schema': ref('Error')}}}
    run_cancel = paths['/api/v1/runs/{run_id}/cancel']['post']
    run_cancel['description'] = 'Cancel a queued or running chat run. Repeated cancellation returns the saved terminal state.'
    run_cancel['responses']['202']['headers'] = no_store
    run_cancel['responses']['404'] = run_read['responses']['404']
    conversation_member = conversation + '/videos/{video_id}'
    run_member = '/api/v1/runs/{run_id}/videos/{video_id}'
    conversation_read = paths[conversation]['get']
    conversation_read['description'] = 'Read the saved conversation scope after rechecking current ownership and membership.'
    conversation_read['responses']['200']['headers'] = no_store
    for entry in (conversation_create, collection_conversation, conversation_read):
        entry['responses']['404'] = {'description': 'The requested scope is inaccessible.',
                                     'content': {'application/json': {'schema': ref('Error')}}}
    for base, name, tag, description in (
        (workspace + '/versions/{version_id}', 'getSourceEvidence', 'assets',
         'Read one original subtitle segment or source frame from an owned current version.'),
        (conversation, 'getConversationEvidence', 'chat',
         'Read one original subtitle segment or source frame from the authorized conversation’s pinned version.'),
        (conversation_member, 'getCollectionConversationEvidence', 'chat',
         'Read original evidence from the pinned version of a collection member that is still accessible.'),
        (run_member, 'getRunEvidence', 'chat',
         'Read original evidence from a still-accessible video and version in the saved run scope.'),
        (note_path, 'getNoteEvidence', 'notes', 'Read original evidence cited by the pinned note baseline.'),
    ):
        evidence = operation(base + '/evidence/{kind}/{evidence_id}', 'get', name, tag, 'SourceEvidence', description=description)
        next(parameter for parameter in evidence['parameters'] if parameter['name'] == 'kind')['schema'] = {
            'type': 'string', 'enum': ['transcript', 'frame'],
        }
        evidence['responses']['200']['headers'] = no_store
        evidence['responses']['404'] = {
            'description': 'The evidence does not belong to the requested authorized video version.',
            'content': {'application/json': {'schema': ref('Error')}},
        }
    web_source = operation('/api/v1/runs/{run_id}/web-sources/{source_id}', 'get', 'getWebSource', 'chat', 'WebSource',
                           description='Read a saved web excerpt from an accessible conversation run without fetching the page.')
    web_source['responses']['200']['headers'] = no_store
    web_source['responses']['404'] = {
        'description': 'The source does not exist in the requested run or its conversation scope is inaccessible.',
        'content': {'application/json': {'schema': ref('Error')}},
    }
    capture_frame = operation(workspace + '/frames', 'post', 'captureFrame', 'assets', 'VideoFrame', 'FrameRequest',
                              description='Capture the decoded source frame at or before the requested millisecond.')
    capture_frame['responses']['200']['headers'] = no_store
    for status, description in (
        ('404', 'The video is inaccessible or has no bound MP4 source.'),
        ('409', 'The requested version is no longer current.'),
        ('422', 'There is no decodable source frame at the requested time.'),
    ):
        capture_frame['responses'][status] = {'description': description, 'content': {'application/json': {'schema': ref('Error')}}}
    frame_page = operation(workspace + '/frames', 'get', 'getVideoFrames', 'assets', 'FramePage',
                           description='Read the most recent 20 screenshots for the current video version.')
    frame_page['responses']['200']['headers'] = no_store
    for base, name, tag, description in (
        (workspace, 'getFrameImage', 'assets', 'Read the JPEG for an authorized current-version frame.'),
        (conversation, 'getConversationFrameImage', 'chat', 'Read a JPEG from the authorized conversation’s pinned version.'),
        (conversation_member, 'getCollectionConversationFrameImage', 'chat',
         'Read a JPEG from the pinned version of a collection member that is still accessible.'),
        (run_member, 'getRunFrameImage', 'chat', 'Read a JPEG from a still-accessible video and version in the saved run scope.'),
        (note_path, 'getNoteFrameImage', 'notes', 'Read a JPEG cited by the pinned note baseline.'),
    ):
        frame_image = operation(base + '/frames/{frame_id}/image', 'get', name, tag, description=description)
        frame_image['responses']['200'].update({
            'content': {'image/jpeg': {'schema': {'type': 'string', 'format': 'binary'}}},
            'headers': {'Cache-Control': {'schema': {'type': 'string', 'const': 'private, no-store'}}},
        })
        if base in (conversation_member, run_member):
            frame_image['responses']['404'] = {
                'description': 'The frame does not belong to an accessible member’s pinned version.',
                'content': {'application/json': {'schema': ref('Error')}},
            }
    chapter_frames = operation(workspace + '/chapter-frames', 'get', 'getChapterFrames', 'assets', 'ChapterFrames',
                               description='Read auto-selected source frames or per-chapter omission reasons.')
    chapter_frames['responses']['200']['headers'] = no_store
    frame_analyses = workspace + '/frames/{frame_id}/analyses'
    analysis_start = operation(frame_analyses, 'post', 'startFrameAnalysis', 'assets', 'FrameAnalysis',
                               'FrameAnalysisRequest', status=202,
                               description='Queue single-frame OCR or description and reuse an identical model input.')
    analysis_start['responses']['202']['headers'] = no_store
    analysis_start['responses']['503'] = {'description': 'No vision model is configured.',
                                        'content': {'application/json': {'schema': ref('Error')}}}
    analysis_start['responses']['409'] = {'description': 'The requested version is no longer current.',
                                        'content': {'application/json': {'schema': ref('Error')}}}
    analysis_list = operation(frame_analyses, 'get', 'getFrameAnalyses', 'assets', 'FrameAnalysisPage',
                              description='Read the latest result or task status for each single-frame analysis kind.')
    analysis_list['responses']['200']['headers'] = no_store
    illustrated_note = operation(workspace + '/illustrated-note', 'get', 'getIllustratedNote', 'assets', 'IllustratedNote',
                                 description='Read the saved source-grounded illustrated note for the current version.')
    illustrated_note['responses']['200']['headers'] = no_store
    illustrated_note['responses']['404'] = {'description': 'The video is inaccessible or has no saved note.',
                                            'content': {'application/json': {'schema': ref('Error')}}}
    for suffix, name, schema, description in (
        ('chapters', 'getVideoChapters', 'ChapterOutline', 'Read the saved chapter outline for the current video version.'),
        ('playback', 'getPlaybackGrant', 'PlaybackGrant', 'Authorize the current or explicitly selected MP4 version for 15 minutes.'),
    ):
        entry = operation(workspace + '/' + suffix, 'get', name, 'assets', schema, description=description)
        entry['responses']['200']['headers'] = no_store
        entry['responses']['404'] = {'description': 'No authorized source or saved outline for the current version.',
                                     'content': {'application/json': {'schema': ref('Error')}}}
        if suffix == 'playback':
            entry['parameters'].append({'name': 'version_id', 'in': 'query', 'schema': ID,
                                        'description': 'Open this exact video version for a note citation.'})
    progress = operation(workspace + '/progress', 'get', 'streamVideoProgress', 'tasks',
                         description='Resume persisted processing events for the current video version.')
    progress['parameters'].append({
        'name': 'Last-Event-ID', 'in': 'header', 'schema': {'type': 'string', 'maxLength': 57},
        'description': 'Use the most recently received version UUID and sequence, separated by a colon.',
    })
    progress['responses']['200'].update({
        'headers': no_store,
        'content': {'text/event-stream': {'schema': {'type': 'string'}}},
    })
    progress['responses']['409'] = {'description': 'The current video version changed. Request a fresh snapshot and stream.',
                                    'content': {'application/json': {'schema': ref('Error')}}}
    progress['x-sse-events'] = {'progress.ready': ref('ProgressReady'), 'task.changed': ref('Task'),
                                'options.changed': obj({}), 'progress.reset': obj({})}
    for method in ('get', 'head'):
        media = operation('/api/v1/playback-data/{video_id}', method, method + 'PlaybackData', 'assets',
                          public=True, description='Serve an authorized MP4 source, including byte ranges.')
        media['parameters'].extend([
            {'name': 'grant', 'in': 'query', 'required': True, 'schema': {'type': 'string', 'maxLength': 160}},
            {'name': 'Range', 'in': 'header', 'schema': {'type': 'string'}},
        ])
        media['responses']['206'] = {'description': 'Partial MP4 content.',
                                     'headers': {'Content-Range': {'schema': {'type': 'string'}}}}
        media['responses']['416'] = {'description': 'Requested byte range is not satisfiable.'}
        if method == 'get':
            for status in ('200', '206'):
                media['responses'][status]['content'] = {'video/mp4': {'schema': {'type': 'string', 'format': 'binary'}}}
    transcript_page = operation('/api/v1/videos/{video_id}/transcript', 'get', 'listTranscriptSegments', 'assets',
                                'TranscriptPage', description='List ordered transcript segments for the current video version.')
    transcript_page['parameters'].append({
        'name': 'q', 'in': 'query', 'schema': {'type': 'string', 'maxLength': 120},
        'description': 'Find a case-insensitive substring within each segment. Reuse the same keyword with a cursor.',
    })
    transcript_page['responses']['200']['headers'] = {'Cache-Control': {'schema': {'type': 'string', 'const': 'no-store'}}}
    transcript_page['responses']['409'] = {'description': 'The version in the cursor is no longer current.',
                                         'content': {'application/json': {'schema': ref('Error')}}}
    video_summary = operation('/api/v1/videos/{video_id}/summary', 'get', 'getVideoSummary', 'assets',
                              'VideoSummary', description='Read the latest saved summary for the current transcript.')
    video_summary['responses']['200']['headers'] = {'Cache-Control': {'schema': {'type': 'string', 'const': 'no-store'}}}
    video_summary['responses']['404'] = {
        'description': 'The video is inaccessible or has no saved summary for the current transcript.',
        'content': {'application/json': {'schema': ref('Error')}},
    }
    addition = operation('/api/v1/videos/{video_id}/versions/{version_id}/processing-options', 'put',
                         'addProcessingOptions', 'assets', 'Video', 'ProcessingOptionsAddition',
                         description='Add options to the current processing version using its existing transcript.')
    addition['responses']['409'] = {'description': 'The requested version is no longer current.',
                                    'content': {'application/json': {'schema': ref('Error')}}}
    upload_data = operation('/api/v1/upload-data/{upload_id}', 'put', 'putUploadData', 'assets',
                            status=204, public=True, description='Send the original bytes to the signed upload address.')
    upload_data['parameters'].append({
        'name': 'signature', 'in': 'query', 'required': True, 'schema': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'},
    })
    upload_data['requestBody'] = {
        'required': True,
        'content': {media: {'schema': {'type': 'string', 'format': 'binary'}}
                    for media in ('video/mp4', 'application/x-subrip', 'text/vtt')},
    }
    operation('/health/live', 'get', 'checkLiveness', 'health', 'Health', public=True,
              description='Check whether the API process is serving requests.')
    readiness = operation('/health/ready', 'get', 'checkReadiness', 'health', 'Health', public=True,
                          description='Check whether the database is reachable.')
    readiness['responses']['503'] = {
        'description': 'Database is unavailable.',
        'content': {'application/json': {'schema': ref('Error')}},
    }
    operation('/api/v1/collections', 'post', 'createCollection', 'collections',
              'Collection', 'CollectionCreate', 201, idempotent=True)
    operation('/api/v1/collections', 'get', 'listCollections', 'collections', 'CollectionPage')
    collection = '/api/v1/collections/{collection_id}'
    operation(collection, 'get', 'getCollection', 'collections', 'Collection')
    operation(collection, 'patch', 'renameCollection', 'collections', 'Collection', 'CollectionUpdate',
              description='The submitted revision must match the current collection revision.')
    operation(collection + '/items', 'get', 'listCollectionItems', 'collections', 'CollectionItemPage',
              description='Page through accessible members in collection order.')
    schemas['CollectionOverviewItem'] = obj({
        'video_id': ID, 'position': REVISION, 'title': TEXT,
        'version_id': {'type': ['string', 'null'], 'format': 'uuid'},
        'note_id': {'type': ['string', 'null'], 'format': 'uuid'},
        'note_revision': {'type': ['integer', 'null'], 'minimum': 1},
        'chapters': {'type': 'array', 'items': ref('Chapter')},
    }, ['video_id', 'position', 'title', 'version_id', 'note_id', 'note_revision', 'chapters'])
    schemas['CollectionOverview'] = obj({
        'id': ID, 'title': TEXT, 'revision': REVISION, 'items': {'type': 'array', 'items': ref('CollectionOverviewItem')},
    }, ['id', 'title', 'revision', 'items'])
    overview = operation(collection + '/overview', 'get', 'getCollectionOverview', 'collections', 'CollectionOverview',
                         description='Return ordered visible videos, saved outlines, and current note revisions.')
    private_no_store = {'schema': {'type': 'string', 'const': 'private, no-store'}}
    overview['responses']['200']['headers'] = {'Cache-Control': private_no_store}
    operation(collection + '/items/order', 'patch', 'moveCollectionItem', 'collections',
              'Collection', 'CollectionMove', description='Move the member before the given member, or to the end when null. A stale revision returns 409.')
    operation(collection + '/items/{video_id}', 'put', 'addCollectionItem', 'collections', 'Collection',
              description='Append an existing accessible video. Adding an existing member has no effect.')
    operation(collection + '/items/{video_id}', 'delete', 'removeCollectionItem', 'collections', status=204,
              description='Remove a member without deleting the source video.')
    operation(collection + '/import-batches', 'post', 'createImportBatch', 'imports',
              'ImportBatch', 'ImportBatchCreate', 201, idempotent=True,
              description='Register ordered upload intents. Each upload ID must be distinct, owned by the caller and unused.')
    batch = '/api/v1/import-batches/{batch_id}'
    item = batch + '/items/{item_id}'
    operation(batch, 'get', 'getImportBatch', 'imports', 'ImportBatch',
              description='Return items in submit order and counts calculated from those items.')
    operation(batch + '/confirm', 'post', 'confirmImportBatch', 'imports', 'ImportBatch', status=202,
              idempotent=True, description='Confirm eligible items independently. Each response reports per-item state and errors.')
    operation(item + '/confirm', 'post', 'confirmImportItem', 'imports', 'ImportItem', status=202,
              idempotent=True, description='Confirm one item using the validated immutable upload bytes.')
    operation(batch + '/cancel', 'post', 'cancelImportBatch', 'imports', 'ImportBatch', status=202,
              description='Request cancellation of incomplete items in this batch.')
    operation(item + '/cancel', 'post', 'cancelImportItem', 'imports', 'ImportItem', status=202,
              description='Request cancellation of this item without affecting other items.')
    event = operation('/api/v1/runs/{run_id}/events', 'get', 'watchRun', 'runs',
                      description='Replay durable run events after <run_id>:<seq>. Reconnect to request the next page.')
    event['parameters'].append({'name': 'Last-Event-ID', 'in': 'header', 'schema': {'type': 'string'}})
    event['responses']['200']['content'] = {'text/event-stream': {'schema': {'type': 'string'}}}
    event['responses']['200']['headers'] = no_store
    for path, name, content_type in [('/notes/{note_id}/export', 'exportNote', 'application/zip'), ('/eval/experiments/{experiment_id}/export', 'exportExperiment', 'text/csv')]:
        export = operation('/api/v1' + path, 'get', name, 'exports')
        export['responses']['200']['content'] = {content_type: {'schema': {'type': 'string', 'format': 'binary'}}}
    operation(collection + '/export', 'get', 'exportCollection', 'exports')
    for path in (note_path + '/export', collection + '/export'):
        export = paths[path]['get']
        export['description'] = 'Download saved Markdown, referenced JPEGs, and a version manifest as ZIP.'
        export['parameters'].append({'name': 'revision', 'in': 'query', 'schema': REVISION,
                                     'description': 'Require the current note or collection revision to match.'})
        export['responses']['200'].update({
            'content': {'application/zip': {'schema': {'type': 'string', 'format': 'binary'}}},
            'headers': {'Cache-Control': private_no_store, 'Content-Disposition': {'schema': {'type': 'string'}}},
        })
        for status, description in ('409', 'Revision changed.'), ('413', 'Archive size limit exceeded.'), ('503', 'Export capacity is busy.'):
            export['responses'][status] = {'description': description, 'content': {'application/json': {'schema': ref('Error')}}}
    comparison = operation('/api/v1/eval/compare', 'get', 'compareExperiments', 'evaluation', 'EvaluationComparison',
                           description='Compare runs with the same dataset version, split and scorer; show controlled-variable differences.')
    comparison['parameters'] = [{'name': 'experiment_ids', 'in': 'query', 'required': True, 'style': 'form', 'explode': False, 'schema': {'type': 'array', 'minItems': 2, 'maxItems': 4, 'items': ID}}]
    for path, entries in paths.items():
        if path.startswith('/api/v1/eval/'):
            for entry in entries.values():
                for parameter in entry.get('parameters', []):
                    if parameter['name'] == 'cursor':
                        parameter['schema'] = ID
                for status, response in entry['responses'].items():
                    if status.startswith('2'):
                        response['headers'] = no_store
    document = {'openapi': '3.1.0', 'info': {'title': 'Video Assistant API', 'version': '0.2.3', 'description': 'Public interface contract for the video assistant.'}, 'servers': [{'url': 'http://localhost:8080'}], 'security': [{'BearerAuth': []}], 'paths': paths, 'components': {'securitySchemes': {'BearerAuth': {'type': 'http', 'scheme': 'bearer', 'bearerFormat': 'JWT'}}, 'schemas': schemas}}
    output = ROOT / 'contracts/openapi.json'
    rendered = json.dumps(document, ensure_ascii=False, indent=2) + '\n'
    if args.check:
        if output.read_text('utf-8') != rendered:
            parser.exit(1, 'OpenAPI is out of date. Run scripts/build_contracts.py.\n')
        return
    output.parent.mkdir(exist_ok=True)
    output.write_text(rendered, encoding='utf-8')
    print('Wrote', len(paths), 'paths and', len(schemas), 'schemas')


if __name__ == '__main__':
    main()

