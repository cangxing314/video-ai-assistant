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
