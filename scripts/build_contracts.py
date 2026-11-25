"""Materialize the initial API contract; contains no HTTP implementation."""
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def obj(properties, required=()):
    return {'type': 'object', 'properties': properties, 'required': list(required), 'additionalProperties': False}


def ref(name):
    return {'$ref': '#/components/schemas/' + name}


ID = {'type': 'string', 'format': 'uuid'}
TEXT = {'type': 'string', 'minLength': 1}
schemas = {
    'Error': obj({'request_id': TEXT, 'error': obj({'code': TEXT, 'message': TEXT, 'details': {'type': 'object'}}, ['code', 'message'])}, ['request_id', 'error']),
    'Credentials': obj({'account': {'type': 'string', 'minLength': 3, 'maxLength': 191}, 'password': {'type': 'string', 'minLength': 12, 'maxLength': 128}}, ['account', 'password']),
    'Token': obj({'access_token': TEXT, 'token_type': {'const': 'Bearer'}, 'expires_in': {'type': 'integer', 'minimum': 1}}, ['access_token', 'token_type', 'expires_in']),
    'User': obj({'id': ID, 'account': TEXT}, ['id', 'account']),
    'UploadRequest': obj({'filename': TEXT, 'content_type': {'enum': ['video/mp4', 'application/x-subrip', 'text/vtt']}, 'size_bytes': {'type': 'integer', 'minimum': 1, 'maximum': 524288000}, 'sha256': {'type': 'string', 'pattern': '^[0-9a-f]{64}$'}}, ['filename', 'content_type', 'size_bytes', 'sha256']),
    'Upload': obj({'id': ID, 'upload_url': {'type': 'string', 'format': 'uri'}, 'headers': {'type': 'object', 'additionalProperties': {'type': 'string'}}, 'expires_at': {'type': 'string', 'format': 'date-time'}}, ['id', 'upload_url', 'expires_at']),
    'VideoCreate': obj({'upload_id': ID, 'title': {'type': 'string', 'minLength': 1, 'maxLength': 255}, 'source_kind': {'enum': ['video', 'subtitle']}}, ['upload_id', 'title', 'source_kind']),
    'Video': obj({'id': ID, 'title': TEXT, 'source_kind': {'enum': ['video', 'subtitle']}, 'active_version_id': {'type': ['string', 'null'], 'format': 'uuid'}, 'status': TEXT, 'capabilities': {'type': 'array', 'items': {'enum': ['text_search', 'text_qa', 'visual_qa', 'visual_search', 'playback']}}}, ['id', 'title', 'source_kind', 'status', 'capabilities']),
    'Version': obj({'id': ID, 'revision': {'type': 'integer', 'minimum': 1}, 'status': TEXT, 'index_builds': {'type': 'array', 'items': {'type': 'object'}}}, ['id', 'revision', 'status', 'index_builds']),
    'Task': obj({'id': ID, 'stage': TEXT, 'status': {'enum': ['queued', 'running', 'retry_wait', 'succeeded', 'failed', 'cancelled']}, 'attempt_count': {'type': 'integer', 'minimum': 0}, 'error_code': {'type': ['string', 'null']}}, ['id', 'stage', 'status', 'attempt_count']),
    'ConversationCreate': obj({'version_id': ID}, ['version_id']),
    'Conversation': obj({'id': ID, 'video_id': ID, 'version_id': ID}, ['id', 'video_id', 'version_id']),
    'MessageCreate': obj({'content': {'type': 'string', 'minLength': 1, 'maxLength': 8000}, 'playback_ms': {'type': 'integer', 'minimum': 0}}, ['content']),
    'Message': obj({'id': ID, 'seq': {'type': 'integer', 'minimum': 1}, 'role': {'enum': ['user', 'assistant']}, 'content': {'type': 'string'}, 'status': TEXT, 'run_id': ID}, ['id', 'seq', 'role', 'content', 'status', 'run_id']),
    'AnalysisCreate': obj({'version_id': ID, 'kind': {'enum': ['visual_analysis', 'note']}, 'instruction': {'type': 'string', 'maxLength': 8000}}, ['version_id', 'kind']),
    'RunAccepted': obj({'run_id': ID, 'status': {'enum': ['queued', 'running']}, 'events_url': TEXT}, ['run_id', 'status', 'events_url']),
    'Evidence': obj({'video_id': ID, 'version_id': ID, 'evidence_id': ID, 'start_ms': {'type': 'integer', 'minimum': 0}, 'end_ms': {'type': 'integer', 'minimum': 1}, 'modality': {'enum': ['transcript', 'visual']}, 'excerpt': {'type': 'string'}}, ['video_id', 'version_id', 'evidence_id', 'start_ms', 'end_ms', 'modality']),
    'Run': obj({'id': ID, 'kind': TEXT, 'status': {'enum': ['queued', 'running', 'retry_wait', 'cancel_requested', 'succeeded', 'partially_succeeded', 'failed', 'cancelled', 'timed_out']}, 'result': {'type': ['object', 'null']}, 'usage': {'type': 'object'}, 'evidence': {'type': 'array', 'items': ref('Evidence')}}, ['id', 'kind', 'status', 'evidence']),
    'SearchRequest': obj({'query': {'type': 'string', 'minLength': 1, 'maxLength': 2000}, 'video_ids': {'type': 'array', 'items': ID, 'maxItems': 50}, 'modality': {'enum': ['transcript', 'visual'], 'default': 'transcript'}, 'limit': {'type': 'integer', 'minimum': 1, 'maximum': 50, 'default': 10}}, ['query']),
    'SearchResponse': obj({'items': {'type': 'array', 'items': ref('Evidence')}, 'incomplete': {'type': 'boolean'}}, ['items', 'incomplete']),
    'Note': obj({'id': ID, 'title': TEXT, 'body_markdown': {'type': 'string'}, 'revision': {'type': 'integer', 'minimum': 1}, 'evidence': {'type': 'array', 'items': ref('Evidence')}}, ['id', 'title', 'body_markdown', 'revision', 'evidence']),
    'NoteUpdate': obj({'title': {'type': 'string', 'minLength': 1, 'maxLength': 255}, 'body_markdown': {'type': 'string', 'maxLength': 200000}, 'revision': {'type': 'integer', 'minimum': 1}}, ['title', 'body_markdown', 'revision']),
    'DatasetImport': obj({'name': TEXT, 'cases': {'type': 'array', 'minItems': 1, 'maxItems': 1000, 'items': {'type': 'object'}}}, ['name', 'cases']),
    'DatasetVersion': obj({'dataset_id': ID, 'version_id': ID, 'revision': {'type': 'integer', 'minimum': 1}, 'case_count': {'type': 'integer', 'minimum': 1}}, ['dataset_id', 'version_id', 'revision', 'case_count']),
    'ExperimentCreate': obj({'dataset_version_id': ID, 'agent_mode': {'enum': ['single', 'multi']}, 'visual_enabled': {'type': 'boolean'}, 'model_config_id': TEXT, 'retrieval_config_id': TEXT, 'graph_revision': TEXT, 'scorer_revision': TEXT}, ['dataset_version_id', 'agent_mode', 'visual_enabled', 'model_config_id', 'retrieval_config_id', 'graph_revision', 'scorer_revision']),
    'Experiment': obj({'id': ID, 'dataset_version_id': ID, 'status': TEXT, 'counts': {'type': 'object'}, 'config_snapshot': {'type': 'object'}, 'results': {'type': 'array', 'items': {'type': 'object'}}}, ['id', 'dataset_version_id', 'status', 'counts', 'config_snapshot']),
}
paths = {}


def page(name):
    return obj({'items': {'type': 'array', 'items': ref(name)}, 'next_cursor': {'type': ['string', 'null']}}, ['items', 'next_cursor'])


def operation(path, method, name, tag, response=None, body=None, status=200, idempotent=False, public=False, description=''):
    parameters = []
    for part in path.split('/'):
        if part.startswith('{'):
            parameters.append({'name': part[1:-1], 'in': 'path', 'required': True, 'schema': ID})
    if idempotent:
        parameters.append({'name': 'Idempotency-Key', 'in': 'header', 'required': True, 'schema': {'type': 'string', 'minLength': 1, 'maxLength': 191}})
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
    schemas.update({'VideoPage': page('Video'), 'VersionPage': page('Version'), 'MessagePage': page('Message'), 'ExperimentPage': page('Experiment')})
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
        ('/videos/{video_id}/conversations', 'post', 'createConversation', 'chat', 'Conversation', 'ConversationCreate', 201, True),
        ('/conversations/{conversation_id}/messages', 'get', 'listMessages', 'chat', 'MessagePage'),
        ('/conversations/{conversation_id}/messages', 'post', 'askVideo', 'chat', 'RunAccepted', 'MessageCreate', 202, True),
        ('/videos/{video_id}/analyses', 'post', 'createAnalysis', 'analysis', 'RunAccepted', 'AnalysisCreate', 202, True),
        ('/runs/{run_id}', 'get', 'getRun', 'runs', 'Run'),
        ('/runs/{run_id}/cancel', 'post', 'cancelRun', 'runs', 'Run', None, 202),
        ('/search', 'post', 'searchAssets', 'search', 'SearchResponse', 'SearchRequest'),
        ('/notes/{note_id}', 'get', 'getNote', 'notes', 'Note'),
        ('/notes/{note_id}', 'patch', 'saveNote', 'notes', 'Note', 'NoteUpdate'),
        ('/eval/datasets/import', 'post', 'importDataset', 'evaluation', 'DatasetVersion', 'DatasetImport', 201, True),
        ('/eval/experiments', 'post', 'createExperiment', 'evaluation', 'Experiment', 'ExperimentCreate', 202, True),
        ('/eval/experiments', 'get', 'listExperiments', 'evaluation', 'ExperimentPage'),
        ('/eval/experiments/{experiment_id}', 'get', 'getExperiment', 'evaluation', 'Experiment'),
        ('/eval/experiments/{experiment_id}/cancel', 'post', 'cancelExperiment', 'evaluation', 'Experiment', None, 202),
    ]
    for route in routes:
        operation('/api/v1' + route[0], *route[1:])
    event = operation('/api/v1/runs/{run_id}/events', 'get', 'watchRun', 'runs', description='Durable events: <run_id>:<seq>; token deltas are best effort. See contracts/events.schema.json.')
    event['parameters'].append({'name': 'Last-Event-ID', 'in': 'header', 'schema': {'type': 'string'}})
    event['responses']['200']['content'] = {'text/event-stream': {'schema': {'type': 'string'}}}
    for path, name, content_type in [('/notes/{note_id}/export', 'exportNote', 'application/zip'), ('/eval/experiments/{experiment_id}/export', 'exportExperiment', 'text/csv')]:
        export = operation('/api/v1' + path, 'get', name, 'exports')
        export['responses']['200']['content'] = {content_type: {'schema': {'type': 'string', 'format': 'binary'}}}
    comparison = operation('/api/v1/eval/compare', 'get', 'compareExperiments', 'evaluation', description='Only compare runs with the same dataset/material/scorer snapshots; show other config differences explicitly.')
    comparison['parameters'] = [{'name': 'experiment_ids', 'in': 'query', 'required': True, 'style': 'form', 'explode': False, 'schema': {'type': 'array', 'minItems': 2, 'maxItems': 4, 'items': ID}}]
    comparison['responses']['200']['content'] = {'application/json': {'schema': {'type': 'object'}}}
    document = {'openapi': '3.1.0', 'info': {'title': 'Video Assistant API - preparation contract', 'version': '0.1.0', 'description': 'Contract only; routes are not implemented yet.'}, 'servers': [{'url': 'http://localhost:8080'}], 'security': [{'BearerAuth': []}], 'paths': paths, 'components': {'securitySchemes': {'BearerAuth': {'type': 'http', 'scheme': 'bearer', 'bearerFormat': 'JWT'}}, 'schemas': schemas}}
    output = ROOT / 'contracts/openapi.json'
    output.parent.mkdir(exist_ok=True)
    output.write_text(json.dumps(document, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    print('Wrote', len(paths), 'paths and', len(schemas), 'schemas')


if __name__ == '__main__':
    main()

