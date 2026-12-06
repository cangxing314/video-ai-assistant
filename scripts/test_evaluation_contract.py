import json
from pathlib import Path
import re
import unittest

from jsonschema import Draft202012Validator, FormatChecker, ValidationError


ROOT = Path(__file__).resolve().parents[1]
SPEC = json.loads((ROOT / 'contracts/openapi.json').read_text('utf-8'))


def validator(schema):
    return Draft202012Validator({**schema, 'components': SPEC['components']}, format_checker=FormatChecker())


def milliseconds(value):
    hours, minutes, seconds = value.split(':')
    whole, partial = seconds.split(',')
    return ((int(hours) * 60 + int(minutes)) * 60 + int(whole)) * 1000 + int(partial)


class EvaluationContractTests(unittest.TestCase):
    def test_frozen_route_controls_and_ratings(self):
        def request(path, method):
            entry = SPEC['paths']['/api/v1/eval' + path][method]
            return validator(entry['requestBody']['content']['application/json']['schema'])

        create = request('/experiments', 'post')
        options = {'dataset_version_id': '11111111-1111-1111-1111-111111111111',
                   'split': 'holdout', 'visual_enabled': False, 'web_enabled': False}
        for mode in ['single', 'fixed', 'multi']:
            create.validate({**options, 'agent_mode': mode})
        with self.assertRaises(ValidationError):
            create.validate({**options, 'agent_mode': 'single', 'scorer_revision': 'client override'})
        review = request('/experiments/{experiment_id}/results/{result_id}/review', 'put')
        review.validate({'correct': False, 'evidence_supported': True, 'notes': 'Needs a stronger answer'})
        with self.assertRaises(ValidationError):
            review.validate({'correct': False})

    def test_route_regression_ranges_and_keywords_match_their_source(self):
        assets = json.loads((ROOT / 'evaluation/fixtures/assets.json').read_text('utf-8'))
        cases = [json.loads(line) for line in
                 (ROOT / 'evaluation/datasets/route-regression.jsonl').read_text('utf-8').splitlines() if line.strip()]
        self.assertEqual(len(cases), 30)
        check_case = validator(SPEC['components']['schemas']['EvaluationCase'])
        groups = {}
        for case in cases:
            with self.subTest(case=case['case_id']):
                check_case.validate(case)
                self.assertEqual(case['provenance'], 'synthetic_fixture')
                alias = case['input']['asset_ref']
                self.assertEqual(groups.setdefault(alias, case['split']), case['split'])
                expected = case['expected']
                if case['category'] == 'qa':
                    text = (ROOT / assets[alias]['path']).read_text('utf-8')
                    spans = {(milliseconds(start), milliseconds(end)): caption for start, end, caption in
                             re.findall(r'(?m)^(\S+) --> (\S+)\n([^\n]+)', text)}
                    self.assertEqual(len(expected['reference_ranges']), 1)
                    evidence = expected['reference_ranges'][0]
                    caption = spans[evidence['start_ms'], evidence['end_ms']]
                    for keyword in expected['keywords']:
                        self.assertIn(keyword.casefold(), caption.casefold())
                else:
                    self.assertTrue(expected['must_abstain'])
                    if case['category'] == 'visual':
                        self.assertFalse(assets[alias]['has_video'])
                        self.assertTrue(expected['must_explain_missing_video'])
        self.assertEqual(set(groups.values()), {'development', 'holdout'})

    def test_exported_contract_accepts_transcript_derived_cases(self):
        source = ROOT / 'evaluation/datasets/route-regression.jsonl'
        example = json.loads(source.read_text('utf-8').splitlines()[0])
        check_case = validator(SPEC['components']['schemas']['EvaluationCase'])
        check_case.validate({**example, 'provenance': 'transcript_derived'})
        with self.assertRaises(ValidationError):
            check_case.validate({**example, 'provenance': 'unknown'})

if __name__ == '__main__':
    unittest.main()
