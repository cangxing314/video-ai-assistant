import json
import unittest
from pathlib import Path
from uuid import uuid4

from jsonschema import Draft202012Validator, FormatChecker, ValidationError

ROOT = Path(__file__).resolve().parents[1]
SPEC = json.loads((ROOT / 'contracts/openapi.json').read_text('utf-8'))


def validator_for(schema):
    return Draft202012Validator(
        {**schema, 'components': SPEC['components']}, format_checker=FormatChecker()
    )


def request_schema(path, method):
    return SPEC['paths']['/api/v1' + path][method]['requestBody']['content']['application/json']['schema']


class ImportContractTests(unittest.TestCase):
    def setUp(self):
        self.first = {
            'upload_id': str(uuid4()), 'title': '访谈', 'source_kind': 'video',
            'processing_options': ['summary'],
        }
        self.second = {
            'upload_id': str(uuid4()), 'title': '字幕', 'source_kind': 'subtitle',
            'processing_options': ['qa_index'],
        }

    def test_batch_accepts_two_distinct_product_selections(self):
        validator = validator_for(request_schema('/collections/{collection_id}/import-batches', 'post'))
        validator.validate({'items': [self.first, self.second]})
        with self.assertRaises(ValidationError):
            validator.validate({'items': []})
        with self.assertRaises(ValidationError):
            validator.validate({'items': [self.first] * 11})

    def test_batch_rejects_invalid_processing_options_and_object_keys(self):
        validator = validator_for(request_schema('/collections/{collection_id}/import-batches', 'post'))
        for options in ([], ['summary', 'summary'], ['unknown']):
            with self.subTest(options=options), self.assertRaises(ValidationError):
                validator.validate({'items': [{**self.first, 'processing_options': options}]})
        with self.assertRaises(ValidationError):
            validator.validate({'items': [{**self.first, 'source_object_key': 'private/object'}]})

    def test_single_upload_keeps_original_request_shape(self):
        validator = validator_for(request_schema('/videos', 'post'))
        validator.validate({key: self.first[key] for key in ('upload_id', 'title', 'source_kind')})

    def test_bilibili_link_import_contract_has_retry_identity_and_saved_failure(self):
        path = '/api/v1/link-imports'
        operation = SPEC['paths'][path]['post']
        self.assertIn('Idempotency-Key', {parameter['name'] for parameter in operation['parameters']})
        request = validator_for(request_schema('/link-imports', 'post'))
        source = 'https://www.bilibili.com/video/BV13x41117TL?p=1'
        request.validate({'url': source, 'processing_options': ['chapters']})
        with self.assertRaises(ValidationError):
            request.validate({'url': 'https://unrelated.example/video/av123', 'processing_options': ['chapters']})
        page = SPEC['paths'][path]['get']['responses']['200']['content']['application/json']['schema']
        validator_for(page).validate({'enabled': True, 'next_cursor': None, 'items': [{
            'id': str(uuid4()), 'source_url': source, 'status': 'failed', 'title': None, 'video_id': None,
            'error_code': 'LINK_LOGIN_REQUIRED', 'created_at': '2026-11-26T00:00:00Z',
        }]})

    def test_task_history_filters_and_returns_saved_attempts(self):
        operation = SPEC['paths']['/api/v1/tasks']['get']
        self.assertEqual({p['name'] for p in operation['parameters']}, {'batch_id', 'version_id', 'status', 'cursor', 'limit'})
        attempts = SPEC['paths']['/api/v1/tasks/{task_id}/attempts']['get']['responses']['200']
        validator_for(attempts['content']['application/json']['schema']).validate({'items': [{
            'attempt_no': 1, 'status': 'failed', 'error_code': 'SOURCE_MISSING',
            'started_at': '2026-11-26T00:00:00Z', 'finished_at': '2026-11-26T00:00:01Z',
        }]})

    def test_video_response_reports_transcript_availability(self):
        operation = SPEC['paths']['/api/v1/videos/{video_id}']['get']
        schema = operation['responses']['200']['content']['application/json']['schema']
        validator = validator_for(schema)
        video = {
            'id': str(uuid4()), 'title': '访谈', 'source_kind': 'video',
            'active_version_id': None, 'status': 'processing', 'capabilities': [], 'task_ids': [],
        }
        result = {'version_id': str(uuid4()), 'status': 'unavailable', 'segment_count': 0, 'reason': 'no_speech'}
        validator.validate(video)
        validator.validate({**video, 'transcript': result})
        validator.validate({**video, 'transcript': {
            'version_id': result['version_id'], 'status': 'available', 'segment_count': 3,
            'source': 'asr', 'languages': ['zh', 'en'], 'model': 'fixture',
        }})
        with self.assertRaises(ValidationError):
            validator.validate({**video, 'transcript': {**result, 'status': 'unknown'}})

    def test_transcript_page_returns_version_and_millisecond_segments(self):
        operation = SPEC['paths']['/api/v1/videos/{video_id}/transcript']['get']
        self.assertIn('409', operation['responses'])
        parameters = {p['name']: p for p in operation['parameters']}
        self.assertEqual(set(parameters), {'video_id', 'cursor', 'limit', 'q'})
        self.assertEqual(parameters['q']['schema']['maxLength'], 120)
        validator = validator_for(operation['responses']['200']['content']['application/json']['schema'])
        page = {'version_id': str(uuid4()), 'items': [], 'next_cursor': None}
        validator.validate(page)
        cue = {'id': str(uuid4()), 'ordinal': 0, 'start_ms': 125, 'end_ms': 1000, 'text': '第一段'}
        validator.validate({**page, 'items': [cue]})
        with self.assertRaises(ValidationError):
            validator.validate({**page, 'items': [{**cue, 'start_ms': -1}]})

    def test_video_summary_has_a_version_and_saved_input_key(self):
        operation = SPEC['paths']['/api/v1/videos/{video_id}/summary']['get']
        self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
        self.assertIn('404', operation['responses'])
        response = operation['responses']['200']
        self.assertEqual(response['headers']['Cache-Control']['schema']['const'], 'no-store')
        validator = validator_for(response['content']['application/json']['schema'])
        summary = {
            'version_id': str(uuid4()), 'input_key': 'a' * 64, 'model': 'fixture',
            'prompt_revision': 1, 'segment_count': 2, 'summary': '会议讨论了下周安排。',
        }
        validator.validate(summary)
        with self.assertRaises(ValidationError):
            validator.validate({**summary, 'input_key': 'fixture'})

    def test_video_workspace_describes_media_ranges_and_durable_events(self):
        video = '/api/v1/videos/{video_id}'
        grant = SPEC['paths'][video + '/playback']['get']
        self.assertEqual(grant.get('security', SPEC['security']), [{'BearerAuth': []}])
        for method in ('get', 'head'):
            media = SPEC['paths']['/api/v1/playback-data/{video_id}'][method]
            self.assertEqual({p['name'] for p in media['parameters'] if p.get('required')}, {'video_id', 'grant'})
            self.assertIn('Content-Range', media['responses']['206']['headers'])
            self.assertIn('416', media['responses'])
        stream = SPEC['paths'][video + '/progress']['get']
        self.assertIn('text/event-stream', stream['responses']['200']['content'])
        self.assertIn('409', stream['responses'])
        self.assertIn('Last-Event-ID', {p['name'] for p in stream['parameters'] if p['in'] == 'header'})
        self.assertEqual(set(stream['x-sse-events']), {'progress.ready', 'progress.reset', 'task.changed', 'options.changed'})

    def test_chapter_outline_contains_version_time_and_original_segment(self):
        chapters = SPEC['paths']['/api/v1/videos/{video_id}/chapters']['get']['responses']['200']
        validator = validator_for(chapters['content']['application/json']['schema'])
        chapter = {
            'id': str(uuid4()), 'title': '课前预习', 'start_ms': 1250, 'end_ms': 3000,
            'key_points': [{'segment_id': str(uuid4()), 'text': '准备笔记本'}],
        }
        outline = {'version_id': str(uuid4()), 'generator': 'transcript-outline/v1', 'items': [chapter]}
        validator.validate(outline)
        with self.assertRaises(ValidationError):
            validator.validate({**outline, 'items': [{**chapter, 'key_points': [{'text': '缺少原文引用'}]}]})

    def test_manual_screenshot_uses_video_version_and_precise_frame_timestamp(self):
        path = '/videos/{video_id}/frames'
        version = str(uuid4())
        capture = validator_for(request_schema(path, 'post'))
        capture.validate({'version_id': version, 'at_ms': 0})
        with self.assertRaises(ValidationError):
            capture.validate({'version_id': version, 'at_ms': -1})
        operation = SPEC['paths']['/api/v1' + path]['post']
        self.assertIn('409', operation['responses'])
        frame = validator_for(operation['responses']['200']['content']['application/json']['schema'])
        frame.validate({'id': str(uuid4()), 'version_id': version, 'timestamp_us': 1_250_000,
                        'sha256': 'a' * 64, 'width': 160, 'height': 90})
        image = SPEC['paths']['/api/v1' + path + '/{frame_id}/image']['get']
        self.assertEqual(image.get('security', SPEC['security']), [{'BearerAuth': []}])
        self.assertIn('image/jpeg', image['responses']['200']['content'])

    def test_chapter_frame_has_an_image_or_an_omission_reason(self):
        schema = SPEC['components']['schemas']['ChapterFrame']
        validator = validator_for(schema)
        chapter = {'chapter_id': str(uuid4()), 'reason': 'near_duplicate'}
        validator.validate(chapter)
        with self.assertRaises(ValidationError):
            validator.validate({**chapter, 'reason': 'generic'})
        with self.assertRaises(ValidationError):
            validator.validate({'chapter_id': chapter['chapter_id']})

    def test_frame_analysis_is_bound_to_one_frame_and_preserves_uncertainty(self):
        path = '/videos/{video_id}/frames/{frame_id}/analyses'
        validate_request = validator_for(request_schema(path, 'post'))
        version = str(uuid4())
        validate_request.validate({'version_id': version, 'kind': 'ocr'})
        with self.assertRaises(ValidationError):
            validate_request.validate({'version_id': version, 'kind': 'all'})
        operation = SPEC['paths']['/api/v1' + path]['get']
        validator = validator_for(operation['responses']['200']['content']['application/json']['schema'])
        result = {'model': 'fixture', 'prompt_revision': 1, 'text': '', 'uncertain': False}
        item = {'task_id': str(uuid4()), 'kind': 'ocr', 'status': 'succeeded', 'result': result}
        page = {'version_id': version, 'frame_id': str(uuid4()), 'timestamp_us': 400_000, 'items': [item]}
        validator.validate(page)
        del result['uncertain']
        with self.assertRaises(ValidationError):
            validator.validate(page)

    def test_illustrated_note_blocks_require_their_own_evidence_type(self):
        op = SPEC['paths']['/api/v1/videos/{video_id}/illustrated-note']['get']
        validator = validator_for(op['responses']['200']['content']['application/json']['schema'])
        cue = {'id': str(uuid4()), 'modality': 'transcript', 'start_ms': 1_000, 'end_ms': 5_000}
        frame = {'id': str(uuid4()), 'modality': 'frame', 'timestamp_us': 2_500_125}
        excerpt = {'id': str(uuid4()), 'kind': 'excerpt', 'text': '课堂原话', 'evidence': cue}
        image = {'id': str(uuid4()), 'kind': 'image', 'evidence': frame}
        chapter = {'id': str(uuid4()), 'title': '课堂', 'start_ms': 1_000, 'end_ms': 5_000,
                   'blocks': [excerpt, image]}
        note = {'id': str(uuid4()), 'version_id': str(uuid4()), 'revision': 1,
                'generator': 'illustrated-note/v1', 'title': '示例', 'chapters': [chapter]}
        validator.validate(note)
        image['evidence'] = cue
        with self.assertRaises(ValidationError):
            validator.validate(note)

    def test_source_evidence_keeps_frame_time_distinct_from_subtitle_interval(self):
        path = '/api/v1/videos/{video_id}/versions/{version_id}/evidence/{kind}/{evidence_id}'
        operation = SPEC['paths'][path]['get']
        self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
        self.assertEqual(next(p for p in operation['parameters'] if p['name'] == 'kind')['schema']['enum'],
                         ['transcript', 'frame'])
        response = operation['responses']['200']
        self.assertEqual(response['headers']['Cache-Control']['schema']['const'], 'no-store')
        validate = validator_for(response['content']['application/json']['schema'])
        identity = {'video_id': str(uuid4()), 'version_id': str(uuid4()), 'evidence_id': str(uuid4()),
                    'video_title': '示例', 'sha256': 'a' * 64}
        cue = {**identity, 'kind': 'transcript', 'start_ms': 0, 'end_ms': 1250, 'text': '原字幕'}
        frame = {**identity, 'kind': 'frame', 'timestamp_us': 0, 'width': 160, 'height': 90,
                 'image_url': '/api/v1/videos/' + identity['video_id'] + '/frames/' + identity['evidence_id'] + '/image'}
        validate.validate(cue)
        validate.validate(frame)
        for invalid in ({**cue, 'timestamp_us': 0}, {**frame, 'start_ms': 0}, {**frame, 'kind': 'web'}):
            with self.assertRaises(ValidationError):
                validate.validate(invalid)

    def test_video_conversation_requires_idempotency_and_returns_pinned_version(self):
        route = '/videos/{video_id}/conversations'
        create = SPEC['paths']['/api/v1' + route]['post']
        read = SPEC['paths']['/api/v1/conversations/{conversation_id}']['get']
        self.assertTrue(any(p['name'] == 'Idempotency-Key' and p['required'] for p in create['parameters']))
        self.assertIn('409', create['responses'])
        self.assertIn('404', read['responses'])
        scope = {'id': str(uuid4()), 'video_id': str(uuid4()), 'version_id': str(uuid4())}
        validator_for(request_schema(route, 'post')).validate({'version_id': scope['version_id']})
        for operation, status in ((create, '201'), (read, '200')):
            self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
            result = operation['responses'][status]
            self.assertEqual(result['headers']['Cache-Control']['schema']['const'], 'no-store')
            validator = validator_for(result['content']['application/json']['schema'])
            validator.validate(scope)
            with self.assertRaises(ValidationError):
                validator.validate({'id': scope['id'], 'video_id': scope['video_id']})

    def test_conversation_evidence_scope_is_taken_from_the_path(self):
        root = '/api/v1/conversations/{conversation_id}'
        evidence = SPEC['paths'][root + '/evidence/{kind}/{evidence_id}']['get']
        self.assertEqual({p['name'] for p in evidence['parameters']}, {'conversation_id', 'kind', 'evidence_id'})
        self.assertEqual(evidence['responses']['200']['content']['application/json']['schema'],
                         {'$ref': '#/components/schemas/SourceEvidence'})
        self.assertIn('404', evidence['responses'])
        image = SPEC['paths'][root + '/frames/{frame_id}/image']['get']
        self.assertEqual({p['name'] for p in image['parameters']}, {'conversation_id', 'frame_id'})
        self.assertIn('image/jpeg', image['responses']['200']['content'])
        self.assertEqual(image['responses']['200']['headers']['Cache-Control']['schema']['const'], 'private, no-store')
        for operation in (evidence, image):
            self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])

    def test_collection_conversation_exposes_fixed_order_and_live_scope_state(self):
        route = '/collections/{collection_id}/conversations'
        create = SPEC['paths']['/api/v1' + route]['post']
        self.assertTrue(any(p['name'] == 'Idempotency-Key' and p['required'] for p in create['parameters']))
        self.assertIn('409', create['responses'])
        input_validator = validator_for(request_schema(route, 'post'))
        input_validator.validate({'revision': 3})
        with self.assertRaises(ValidationError):
            input_validator.validate({'revision': 3, 'members': []})
        member = {'video_id': str(uuid4()), 'version_id': None, 'position': 2, 'qa_index_status': 'no_version'}
        scope = {
            'id': str(uuid4()), 'scope_type': 'collection', 'collection_id': str(uuid4()), 'collection_revision': 3,
            'current_collection_revision': 4, 'scope_changed': True, 'snapshot_member_count': 2,
            'inaccessible_member_count': 1, 'ready_member_count': 0, 'unready_member_count': 1, 'members': [member],
        }
        read = SPEC['paths']['/api/v1/conversations/{conversation_id}']['get']
        for operation, status in ((create, '201'), (read, '200')):
            self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
            result = operation['responses'][status]
            self.assertEqual(result['headers']['Cache-Control']['schema']['const'], 'no-store')
            validator = validator_for(result['content']['application/json']['schema'])
            validator.validate(scope)
            with self.assertRaises(ValidationError):
                validator.validate({**scope, 'members': [{key: value for key, value in member.items() if key != 'version_id'}]})
            with self.assertRaises(ValidationError):
                validator.validate({**scope, 'members': [{key: value for key, value in member.items() if key != 'qa_index_status'}]})
            with self.assertRaises(ValidationError):
                validator.validate({**scope, 'members': [{**member, 'qa_index_status': 'inaccessible'}]})
            with self.assertRaises(ValidationError):
                validator.validate({**scope, 'ready_member_count': -1})

    def test_collection_conversation_evidence_requires_the_member_video(self):
        root = '/api/v1/conversations/{conversation_id}/videos/{video_id}'
        evidence = SPEC['paths'][root + '/evidence/{kind}/{evidence_id}']['get']
        self.assertEqual({p['name'] for p in evidence['parameters']}, {'conversation_id', 'video_id', 'kind', 'evidence_id'})
        kind = next(p for p in evidence['parameters'] if p['name'] == 'kind')
        self.assertEqual(kind['schema']['enum'], ['transcript', 'frame'])
        result = evidence['responses']['200']
        self.assertEqual(result['content']['application/json']['schema'], {'$ref': '#/components/schemas/SourceEvidence'})
        self.assertEqual(result['headers']['Cache-Control']['schema']['const'], 'no-store')

        image = SPEC['paths'][root + '/frames/{frame_id}/image']['get']
        self.assertEqual({p['name'] for p in image['parameters']}, {'conversation_id', 'video_id', 'frame_id'})
        result = image['responses']['200']
        self.assertEqual(result['content']['image/jpeg']['schema'], {'type': 'string', 'format': 'binary'})
        self.assertEqual(result['headers']['Cache-Control']['schema']['const'], 'private, no-store')

        for operation in (evidence, image):
            self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
            self.assertTrue(all(p['in'] == 'path' and p['required'] for p in operation['parameters']))
            missing = operation['responses']['404']['content']['application/json']['schema']
            self.assertEqual(missing, {'$ref': '#/components/schemas/Error'})

    def test_web_source_is_a_saved_run_reference_with_its_own_type(self):
        path = '/api/v1/runs/{run_id}/web-sources/{source_id}'
        self.assertEqual(set(SPEC['paths'][path]), {'get'})
        operation = SPEC['paths'][path]['get']
        self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
        self.assertEqual({p['name'] for p in operation['parameters']}, {'run_id', 'source_id'})
        self.assertTrue(all(p['in'] == 'path' and p['required'] for p in operation['parameters']))
        response = operation['responses']['200']
        self.assertEqual(response['headers']['Cache-Control']['schema']['const'], 'no-store')
        self.assertIn('404', operation['responses'])
        validate = validator_for(response['content']['application/json']['schema'])
        source = {
            'kind': 'web', 'run_id': str(uuid4()), 'source_id': str(uuid4()), 'url': 'https://example.invalid/page',
            'title': '', 'excerpt': '已保存的网页片段', 'fetched_at': '2026-01-02T03:04:05Z',
        }
        validate.validate(source)
        for invalid in ({**source, 'kind': 'frame'}, {**source, 'timestamp_us': 0},
                        {**source, 'url': 'file:///private'}, {**source, 'excerpt': ''}, {**source, 'fetched_at': 'yesterday'}):
            with self.assertRaises(ValidationError):
                validate.validate(invalid)
        with self.assertRaises(ValidationError):
            validator_for({'$ref': '#/components/schemas/SourceEvidence'}).validate(source)

    def test_chat_run_distinguishes_transcripts_frames_and_saved_web_evidence(self):
        validator = validator_for({'$ref': '#/components/schemas/Run'})
        run = {'id': str(uuid4()), 'kind': 'chat', 'status': 'succeeded'}
        identity = {'video_id': str(uuid4()), 'version_id': str(uuid4()), 'evidence_id': str(uuid4()),
                    'video_title': '素材', 'sha256': 'c' * 64}
        cue = {**identity, 'kind': 'transcript', 'start_ms': 750, 'end_ms': 1250, 'text': '原字幕'}
        frame = {**identity, 'kind': 'frame', 'timestamp_us': 875321, 'width': 4, 'height': 2, 'image_url': '/image'}
        web = {'kind': 'web', 'run_id': run['id'], 'source_id': str(uuid4()), 'url': 'https://example.invalid/source',
               'title': '网页来源', 'excerpt': '保留的片段', 'fetched_at': '2026-01-02T03:04:05Z'}
        validator.validate({**run, 'evidence': [cue, frame, web]})
        legacy = {k: identity[k] for k in ('video_id', 'version_id', 'evidence_id')}
        legacy.update({'modality': 'visual', 'start_ms': 0, 'end_ms': 1000})
        validator.validate({**run, 'kind': 'visual_analysis', 'evidence': [legacy]})
        for invalid in (legacy, {**cue, 'timestamp_us': 875321}, {**frame, 'start_ms': 750}, {**web, 'video_id': identity['video_id']}):
            with self.assertRaises(ValidationError):
                validator.validate({**run, 'evidence': [invalid]})

    def test_chat_submission_accepts_a_playback_member_and_replays_the_run_status(self):
        route = '/conversations/{conversation_id}/messages'
        ask = SPEC['paths']['/api/v1' + route]['post']
        input_validator = validator_for(request_schema(route, 'post'))
        video = str(uuid4())
        input_validator.validate({'content': '画面展示了什么？', 'playback_ms': 42, 'video_id': video})
        with self.assertRaises(ValidationError):
            input_validator.validate({'content': '画面展示了什么？', 'video_id': video})
        result = ask['responses']['202']
        self.assertEqual(result['headers']['Cache-Control']['schema']['const'], 'no-store')
        self.assertTrue({'404', '409', '503'}.issubset(ask['responses']))
        validator_for(result['content']['application/json']['schema']).validate({
            'run_id': str(uuid4()), 'status': 'partially_succeeded', 'events_url': '/api/v1/runs/fixture/events',
        })

    def test_run_evidence_and_image_are_scoped_by_run_and_video(self):
        root = '/api/v1/runs/{run_id}/videos/{video_id}'
        evidence = SPEC['paths'][root + '/evidence/{kind}/{evidence_id}']['get']
        image = SPEC['paths'][root + '/frames/{frame_id}/image']['get']
        for operation, names, cache in (
            (evidence, {'run_id', 'video_id', 'kind', 'evidence_id'}, 'no-store'),
            (image, {'run_id', 'video_id', 'frame_id'}, 'private, no-store'),
        ):
            self.assertEqual(operation.get('security', SPEC['security']), [{'BearerAuth': []}])
            self.assertEqual({p['name'] for p in operation['parameters']}, names)
            self.assertTrue(all(p['in'] == 'path' and p['required'] for p in operation['parameters']))
            self.assertIn('404', operation['responses'])
            self.assertEqual(operation['responses']['200']['headers']['Cache-Control']['schema']['const'], cache)
        self.assertEqual(evidence['responses']['200']['content']['application/json']['schema'],
                         {'$ref': '#/components/schemas/SourceEvidence'})
        self.assertEqual(next(p for p in evidence['parameters'] if p['name'] == 'kind')['schema']['enum'],
                         ['transcript', 'frame'])
        self.assertEqual(image['responses']['200']['content']['image/jpeg']['schema'], {'type': 'string', 'format': 'binary'})

    def test_signed_upload_path_and_media_specific_size_limit(self):
        upload = SPEC['paths']['/api/v1/upload-data/{upload_id}']['put']
        self.assertEqual(upload['security'], [])
        self.assertTrue(any(parameter['name'] == 'signature' and parameter['required']
                            for parameter in upload['parameters']))
        self.assertIn('204', upload['responses'])
        validator = validator_for(request_schema('/uploads', 'post'))
        options = {'filename': 'test', 'size_bytes': 10485761, 'sha256': '0' * 64}
        validator.validate({**options, 'content_type': 'video/mp4'})
        with self.assertRaises(ValidationError):
            validator.validate({**options, 'content_type': 'text/vtt'})

    def test_video_processing_plan_separates_stages_and_inputs(self):
        operation = SPEC['paths']['/api/v1/videos/{video_id}']['get']
        schema = operation['responses']['200']['content']['application/json']['schema']
        validator = validator_for(schema)
        stage = {'stage': 'summary', 'depends_on': ['ingest_prepare'], 'requires': ['transcript']}
        video = {
            'id': str(uuid4()), 'title': '摘要', 'source_kind': 'subtitle',
            'status': 'queued', 'capabilities': [], 'task_ids': [],
            'processing_plan': {'revision': 1, 'stages': [{'stage': 'ingest_prepare'}, stage]},
        }
        validator.validate(video)
        video['processing_plan']['stages'][1] = {**stage, 'requires': ['unknown']}
        with self.assertRaises(ValidationError):
            validator.validate(video)

    def test_video_supplement_requires_current_version_and_unique_options(self):
        path = '/videos/{video_id}/versions/{version_id}/processing-options'
        operation = SPEC['paths']['/api/v1' + path]['put']
        self.assertIn('409', operation['responses'])
        self.assertEqual({p['name'] for p in operation['parameters'] if p['required']}, {'video_id', 'version_id'})
        validator = validator_for(request_schema(path, 'put'))
        validator.validate({'processing_options': ['summary', 'chapters']})
        with self.assertRaises(ValidationError):
            validator.validate({'processing_options': ['summary', 'summary']})

    def test_task_cancellation_has_an_explicit_intermediate_status(self):
        operation = SPEC['paths']['/api/v1/tasks/{task_id}/cancel']['post']
        schema = operation['responses']['202']['content']['application/json']['schema']
        validator_for(schema).validate({
            'id': str(uuid4()), 'stage': 'ingest_prepare', 'status': 'cancel_requested',
            'attempt_count': 1, 'cancel_requested': True, 'error_code': None,
        })

    def test_batch_response_reports_success_and_failure_separately(self):
        operation = SPEC['paths']['/api/v1/import-batches/{batch_id}/confirm']['post']
        schema = operation['responses']['202']['content']['application/json']['schema']
        validator = validator_for(schema)
        succeeded = {
            **self.first, 'id': str(uuid4()), 'ordinal': 1, 'status': 'succeeded',
            'video_id': str(uuid4()), 'version_id': str(uuid4()), 'task_ids': [str(uuid4())],
            'error_code': None,
        }
        failed = {
            **self.second, 'id': str(uuid4()), 'ordinal': 2, 'status': 'failed',
            'video_id': None, 'version_id': None, 'task_ids': [], 'error_code': 'INVALID_MEDIA',
        }
        statuses = SPEC['components']['schemas']['ImportItem']['properties']['status']['enum']
        counts = dict.fromkeys(statuses, 0)
        counts.update(succeeded=1, failed=1)
        batch = {
            'id': str(uuid4()), 'collection_id': str(uuid4()), 'items': [succeeded, failed],
            'counts': counts,
        }
        validator.validate(batch)
        with self.assertRaises(ValidationError):
            validator.validate({**batch, 'items': [succeeded, {**failed, 'status': 'queued'}]})
        del counts['failed']
        with self.assertRaises(ValidationError):
            validator.validate(batch)

    def test_all_create_and_confirm_routes_require_idempotency_header(self):
        for path in (
            '/collections', '/collections/{collection_id}/import-batches',
            '/import-batches/{batch_id}/confirm', '/import-batches/{batch_id}/items/{item_id}/confirm',
        ):
            with self.subTest(path=path):
                operation = SPEC['paths']['/api/v1' + path]['post']
                self.assertTrue(any(
                    parameter['in'] == 'header' and parameter['name'] == 'Idempotency-Key'
                    and parameter['required'] for parameter in operation['parameters']
                ))

    def test_move_requires_revision_and_an_explicit_destination(self):
        validator = validator_for(request_schema('/collections/{collection_id}/items/order', 'patch'))
        data = {'video_id': str(uuid4()), 'before_video_id': None, 'revision': 1}
        validator.validate(data)
        with self.assertRaises(ValidationError):
            validator.validate({**data, 'revision': 0})
        del data['before_video_id']
        with self.assertRaises(ValidationError):
            validator.validate(data)


if __name__ == '__main__':
    unittest.main()
