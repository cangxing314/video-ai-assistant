"""Validate contracts, fixtures, schema invariants and local links offline."""
import json
import re
from pathlib import Path
import yaml
from jsonschema import Draft202012Validator, FormatChecker
from openapi_spec_validator import validate

ROOT = Path(__file__).resolve().parents[1]



def check_implementation_plan():
    plan = (ROOT / 'docs/implementation-plan.md').read_text('utf-8')
    steps = [int(number) for number in re.findall(r'^\| (\d+) \|', plan, re.MULTILINE)]
    assert steps == list(range(1, 19)), 'Implementation steps must be consecutive from 1 to 18'
    entrypoints = {
        'README.md': 'docs/architecture-v0.5.md',
        'docs/preparation.md': 'architecture-v0.5.md',
        'docs/implementation-plan.md': 'architecture-v0.5.md',
        'docs/api-contract.md': 'architecture-v0.5.md',
        'docs/data-model.md': 'architecture-v0.5.md',
    }
    for filename, architecture_link in entrypoints.items():
        contents = (ROOT / filename).read_text('utf-8')
        assert f']({architecture_link})' in contents, f'{filename} must reference the v0.5 product scope'
    acceptance = (ROOT / 'docs/acceptance.md').read_text('utf-8')
    scenario_ids = re.findall(r'^\| ([A-Z]+\d+) \|', acceptance, re.MULTILINE)
    assert len(scenario_ids) == len(set(scenario_ids)), 'Duplicate acceptance scenario ID'


def main():
    check_implementation_plan()
    spec = json.loads((ROOT / 'contracts/openapi.json').read_text('utf-8'))
    validate(spec)
    operation_ids = [operation['operationId'] for path in spec['paths'].values() for method, operation in path.items() if method in ('get', 'post', 'put', 'patch', 'delete')]
    assert len(operation_ids) == len(set(operation_ids)), 'Duplicate operationId'
    checker = FormatChecker()
    for filename in ('eval-case.schema.json', 'events.schema.json'):
        Draft202012Validator.check_schema(json.loads((ROOT / 'contracts' / filename).read_text('utf-8')))
    case_schema = json.loads((ROOT / 'contracts/eval-case.schema.json').read_text('utf-8'))
    validator = Draft202012Validator(case_schema, format_checker=checker)
    assets = json.loads((ROOT / 'evaluation/fixtures/assets.json').read_text('utf-8'))
    seen = set()
    for dataset in sorted((ROOT / 'evaluation/datasets').glob('*.jsonl')):
        assigned = {}
        for raw in dataset.read_text('utf-8').splitlines():
            if not raw.strip():
                continue
            case = json.loads(raw)
            validator.validate(case)
            assert case['case_id'] not in seen, 'Duplicate case'
            seen.add(case['case_id'])
            ref = case['input']['asset_ref']
            asset = assets[ref]
            assert (ROOT / asset['path']).is_file(), 'Missing fixture'
            if dataset.name != 'preparation-smoke.jsonl':
                split = assigned.setdefault(ref, case['split'])
                assert split == case['split'], 'Fixture is in both dataset splits'
            for span in case['expected'].get('reference_ranges', []):
                assert 0 <= span['start_ms'] < span['end_ms'] <= asset['duration_ms'], 'Invalid reference span'
    compose = yaml.safe_load((ROOT / 'deploy/compose.yaml').read_text('utf-8'))
    for name, service in compose['services'].items():
        for binding in service.get('ports', []):
            assert str(binding).startswith('127.0.0.1:'), f'{name} exposes non-local port'
        for dependency in service.get('depends_on', {}):
            assert dependency in compose['services'], 'Unknown dependency'
    tables = set()
    for migration in sorted((ROOT / 'backend/migrations').glob('*.up.sql')):
        sql = migration.read_text('utf-8')
        for table in re.findall(r'CREATE TABLE (\w+)\s*\(', sql):
            assert table not in tables, f'{migration.name}: duplicate table {table}'
            tables.add(table)
        for target in re.findall(r'(?:REFERENCES|ALTER TABLE) (\w+)', sql):
            assert target in tables, f'{migration.name}: unknown table {target}'
    for filename in [ROOT / 'README.md', *list((ROOT / 'docs').glob('*.md'))]:
        text = filename.read_text('utf-8')
        assert text.count('```') % 2 == 0, f'Unclosed code block in {filename.name}'
        for link in re.findall(r'\]\(([^)]+)\)', text):
            if '://' in link or link.startswith(('#', '/')):
                continue
            assert (filename.parent / link.split('#')[0]).exists(), f'Broken local link in {filename.name}: {link}'
    print(f'PASS: OpenAPI ({len(operation_ids)} operations), schemas, {len(seen)} synthetic cases, Compose, {len(tables)} SQL tables, local links and implementation plan.')
    print('This is preparation validation, not a completed application test.')


if __name__ == '__main__':
    main()
