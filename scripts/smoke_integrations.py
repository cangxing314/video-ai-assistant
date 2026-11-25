"""Real local Redis/checkpoint and Milvus probes, without model calls."""
import json
import sys
import uuid
from pathlib import Path
import urllib.request

ROOT = Path(__file__).resolve().parents[1]


def env_values():
    return dict(line.split('=', 1) for line in (ROOT / '.env').read_text('utf-8').splitlines() if line and not line.startswith('#') and '=' in line)


def post(port, route, body):
    data = json.dumps(body).encode('utf-8')
    request = urllib.request.Request(f'http://127.0.0.1:{port}/v2/vectordb/{route}', data=data, headers={'Content-Type': 'application/json'})
    with urllib.request.urlopen(request, timeout=60) as response:
        result = json.load(response)
    if result.get('code') != 0:
        raise RuntimeError('Milvus request failed: ' + route + ': ' + str(result.get('message')))
    return result


def main():
    from redis import Redis
    from langgraph.checkpoint.redis import RedisSaver
    import pymysql
    config = env_values()
    connection = pymysql.connect(host='127.0.0.1', port=int(config['MYSQL_PORT']), user=config['MYSQL_USER'], password=config['MYSQL_PASSWORD'], database=config['MYSQL_DATABASE'], charset='utf8mb4', autocommit=False)
    try:
        with connection.cursor() as cursor:
            user_id, video_id, version_id = [str(uuid.uuid4()) for _ in range(3)]
            cursor.execute('INSERT INTO users(id,account,password_hash) VALUES(%s,%s,%s)', (user_id, 'prep-' + user_id, 'not-a-login-credential'))
            cursor.execute('INSERT INTO videos(id,owner_id,title,source_kind,original_object_key) VALUES(%s,%s,%s,%s,%s)', (video_id, user_id, 'synthetic smoke', 'subtitle', 'synthetic/not-an-object.srt'))
            cursor.execute('INSERT INTO video_versions(id,video_id,revision,content_sha256,processing_config) VALUES(%s,%s,1,%s,%s)', (version_id, video_id, '0' * 64, '{}'))
            try:
                cursor.execute('INSERT INTO segments(id,version_id,modality,ordinal,start_ms,end_ms,content) VALUES(%s,%s,%s,0,8000,1000,%s)', (str(uuid.uuid4()), version_id, 'transcript', 'invalid synthetic range'))
            except pymysql.err.OperationalError as error:
                assert error.args[0] == 3819, 'Unexpected MySQL error'
            else:
                raise AssertionError('MySQL accepted invalid time range')
            cursor.execute('INSERT INTO idempotency_records(owner_id,scope,request_key,request_sha256,resource_id) VALUES(%s,%s,%s,%s,%s)', (user_id, 'prep', 'same-key', '0' * 64, video_id))
            try:
                cursor.execute('INSERT INTO idempotency_records(owner_id,scope,request_key,request_sha256,resource_id) VALUES(%s,%s,%s,%s,%s)', (user_id, 'prep', 'same-key', '1' * 64, video_id))
            except pymysql.err.IntegrityError as error:
                assert error.args[0] == 1062, 'Unexpected uniqueness error'
            else:
                raise AssertionError('MySQL accepted duplicate idempotency scope')
    finally:
        connection.rollback()
        connection.close()
    print('PASS: MySQL range/uniqueness constraints; synthetic transaction rolled back')
    redis_url = f"redis://:{config['REDIS_PASSWORD']}@127.0.0.1:{config['REDIS_PORT']}/0"
    client = Redis.from_url(redis_url)
    assert client.ping()
    thread_id = 'prep-' + uuid.uuid4().hex
    with RedisSaver.from_conn_string(redis_url) as saver:
        saver.setup()
        checkpoint = {'v': 4, 'id': str(uuid.uuid4()), 'ts': '2026-11-11T00:00:00+00:00', 'channel_values': {'prepared': True}, 'channel_versions': {}, 'versions_seen': {}}
        saved = saver.put({'configurable': {'thread_id': thread_id, 'checkpoint_ns': ''}}, checkpoint, {'source': 'input', 'step': 0, 'parents': {}}, {})
        loaded = saver.get(saved)
        assert loaded['channel_values']['prepared'] is True
        saver.delete_thread(thread_id)
    print('PASS: Redis persistent-checkpoint write/read/delete')
    collection = 'prep_smoke_' + uuid.uuid4().hex[:12]
    port = config['MILVUS_PORT']
    created = False
    try:
        post(port, 'collections/create', {'collectionName': collection, 'dimension': 4, 'metricType': 'COSINE', 'autoId': False})
        created = True
        post(port, 'entities/insert', {'collectionName': collection, 'data': [{'id': 1, 'vector': [1.0, 0.0, 0.0, 0.0], 'source': 'synthetic-preparation'}]})
        result = post(port, 'entities/search', {'collectionName': collection, 'data': [[1.0, 0.0, 0.0, 0.0]], 'limit': 1, 'consistencyLevel': 'Strong'})
        assert result.get('data'), 'No Milvus hit'
        assert result['data'][0]['id'] == 1
        print('PASS: Milvus create/insert/search with synthetic vector')
    finally:
        if created:
            post(port, 'collections/drop', {'collectionName': collection})
            print('Cleaned temporary collection:', collection)
    print('No provider API was called. Queue recovery and business authorization still require application implementation.')


if __name__ == '__main__':
    try:
        main()
    except Exception as error:
        message = str(error)
        try:
            for name, value in env_values().items():
                if value and any(part in name for part in ('PASSWORD', 'SECRET', 'TOKEN', 'API_KEY')):
                    message = message.replace(value, '[REDACTED]')
        except OSError:
            message = '(details unavailable)'
        print('Integration smoke failed:', type(error).__name__, message, file=sys.stderr)
        raise SystemExit(1)

