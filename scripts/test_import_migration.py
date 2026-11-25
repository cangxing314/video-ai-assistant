import os
import unittest
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[1]


def new_id():
    return str(uuid4())


@unittest.skipUnless(os.environ.get('IMPORT_TEST_MYSQL_PORT'), 'requires an isolated MySQL test server')
class ImportMigrationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        import pymysql
        from pymysql.constants import CLIENT

        cls.db_errors = (pymysql.err.IntegrityError, pymysql.err.OperationalError)
        cls.connection = pymysql.connect(
            host='127.0.0.1', port=int(os.environ['IMPORT_TEST_MYSQL_PORT']),
            user=os.environ.get('IMPORT_TEST_MYSQL_USER', 'root'),
            password=os.environ.get('IMPORT_TEST_MYSQL_PASSWORD', ''),
            charset='utf8mb4', client_flag=CLIENT.MULTI_STATEMENTS, autocommit=True,
        )
        cls.addClassCleanup(cls.connection.close)
        schema = 'import_contract_' + uuid4().hex
        with cls.connection.cursor() as cursor:
            cursor.execute(f'CREATE DATABASE `{schema}` CHARACTER SET utf8mb4')
            cls.addClassCleanup(cls.drop_schema, schema)
        cls.connection.select_db(schema)
        cls.apply_migration('000001_initial.up.sql')
        cls.existing_owner, cls.existing_video, cls.existing_version = new_id(), new_id(), new_id()
        with cls.connection.cursor() as cursor:
            cls.create_owner(cursor, cls.existing_owner)
            cls.create_video(cursor, cls.existing_owner, cls.existing_video, cls.existing_version)
        cls.apply_migration('000002_collections_and_imports.up.sql')
        cls.connection.autocommit(False)

    @classmethod
    def apply_migration(cls, name):
        with cls.connection.cursor() as cursor:
            cursor.execute((ROOT / 'backend/migrations' / name).read_text('utf-8'))
            while cursor.nextset():
                pass

    @classmethod
    def drop_schema(cls, schema):
        cls.connection.rollback()
        with cls.connection.cursor() as cursor:
            cursor.execute(f'DROP DATABASE `{schema}`')

    @staticmethod
    def create_owner(cursor, owner):
        cursor.execute(
            'INSERT INTO users (id, account, password_hash) VALUES (%s, %s, %s)',
            (owner, 'test-' + owner, 'fixture'),
        )

    @staticmethod
    def create_video(cursor, owner, video, version):
        cursor.execute(
            'INSERT INTO videos (id, owner_id, title, source_kind, original_object_key) '
            "VALUES (%s, %s, 'Sample', 'subtitle', 'legacy/sample.srt')", (video, owner),
        )
        cursor.execute(
            'INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config) '
            "VALUES (%s, %s, 1, %s, '{}')", (version, video, '1' * 64),
        )

    def setUp(self):
        self.addCleanup(self.connection.rollback)
        self.cursor = self.connection.cursor()
        self.addCleanup(self.cursor.close)
        self.owner, self.other, self.collection, self.batch = new_id(), new_id(), new_id(), new_id()
        self.create_owner(self.cursor, self.owner)
        self.create_owner(self.cursor, self.other)
        self.cursor.execute(
            "INSERT INTO collections (id, owner_id, title, next_position) VALUES (%s, %s, 'Sample', 3)",
            (self.collection, self.owner),
        )
        self.cursor.execute(
            'INSERT INTO import_batches (id, owner_id, collection_id, first_position) VALUES (%s, %s, %s, 1)',
            (self.batch, self.owner, self.collection),
        )

    def add_upload(self, owner):
        upload = new_id()
        self.cursor.execute(
            'INSERT INTO upload_intents (id, owner_id, staging_object_key, content_type, size_bytes, '
            "content_sha256, expires_at) VALUES (%s, %s, %s, 'text/vtt', 32, UNHEX(%s), CURRENT_TIMESTAMP)",
            (upload, owner, 'staging/' + upload, '1' * 64),
        )
        return upload

    def add_item(self, upload, ordinal, options='["summary"]'):
        item = new_id()
        self.cursor.execute(
            'INSERT INTO import_items (id, owner_id, batch_id, upload_id, ordinal, title, source_kind, processing_options) '
            "VALUES (%s, %s, %s, %s, %s, 'Sample', 'subtitle', %s)",
            (item, self.owner, self.batch, upload, ordinal, options),
        )
        return item

    def add_member(self, video, position):
        self.cursor.execute(
            'INSERT INTO collection_items (owner_id, collection_id, video_id, position) VALUES (%s, %s, %s, %s)',
            (self.owner, self.collection, video, position),
        )

    def assert_mysql_error(self, number, call, *args):
        with self.assertRaises(self.db_errors) as result:
            call(*args)
        self.assertEqual(result.exception.args[0], number)

    def test_upgrade_keeps_existing_video_and_version(self):
        self.cursor.execute(
            'SELECT video_id, revision FROM video_versions WHERE id = %s', (self.existing_version,)
        )
        self.assertEqual(self.cursor.fetchone(), (self.existing_video, 1))

    def test_cross_owner_items_and_members_are_rejected(self):
        self.assert_mysql_error(1452, self.add_item, self.add_upload(self.other), 1)
        video = new_id()
        self.create_video(self.cursor, self.other, video, new_id())
        self.assert_mysql_error(1452, self.add_member, video, 1)

    def test_duplicate_upload_ordinal_and_invalid_options_are_rejected(self):
        upload = self.add_upload(self.owner)
        self.add_item(upload, 1)
        self.assert_mysql_error(1062, self.add_item, upload, 2)
        self.assert_mysql_error(1062, self.add_item, self.add_upload(self.owner), 1)
        self.assert_mysql_error(3819, self.add_item, self.add_upload(self.owner), 2, '[]')
        self.assert_mysql_error(3819, self.add_item, self.add_upload(self.owner), 11)

    def test_source_binding_and_membership_keep_reserved_order(self):
        uploads = [self.add_upload(self.owner), self.add_upload(self.owner)]
        items = [self.add_item(upload, position) for position, upload in enumerate(uploads, start=1)]
        first_video, second_video = new_id(), new_id()
        self.assert_mysql_error(
            3819, self.cursor.execute, "UPDATE import_items SET status = 'queued' WHERE id = %s", (items[0],)
        )
        for index, video in ((1, second_video), (0, first_video)):
            version = new_id()
            self.create_video(self.cursor, self.owner, video, version)
            bind_version = (
                'INSERT INTO video_version_sources (version_id, video_id, owner_id, upload_id) '
                'VALUES (%s, %s, %s, %s)'
            )
            self.assert_mysql_error(
                1452, self.cursor.execute, bind_version, (version, video, self.owner, uploads[index])
            )
            self.assert_mysql_error(
                3819, self.cursor.execute,
                'UPDATE upload_intents SET confirmed_video_id = %s, source_object_key = staging_object_key WHERE id = %s',
                (video, uploads[index]),
            )
            self.cursor.execute(
                'UPDATE upload_intents SET confirmed_video_id = %s, source_object_key = %s WHERE id = %s',
                (video, 'sources/' + uploads[index], uploads[index]),
            )
            self.cursor.execute(bind_version, (version, video, self.owner, uploads[index]))
            self.cursor.execute(
                "UPDATE import_items SET status = 'queued', version_id = %s WHERE id = %s",
                (version, items[index]),
            )
            self.add_member(video, index + 1)
        self.cursor.execute(
            'SELECT video_id FROM collection_items WHERE collection_id = %s ORDER BY position',
            (self.collection,),
        )
        self.assertEqual(self.cursor.fetchall(), ((first_video,), (second_video,)))


if __name__ == '__main__':
    unittest.main()
