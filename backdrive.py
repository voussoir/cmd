import argparse
import hashlib
import os
import sqlite3
import sys
import threading
import time

from voussoirkit import betterhelp
from voussoirkit import bytestring
from voussoirkit import dotdict
from voussoirkit import operatornotify
from voussoirkit import pathclass
from voussoirkit import pipeable
from voussoirkit import progressbars
from voussoirkit import spinal
from voussoirkit import sqlhelpers
from voussoirkit import vlogging

log = vlogging.getLogger(__name__, 'backdrive')

PATHS = []

EXCLUDE_DIRECTORIES = '''
$RECYCLE.BIN
site_thumbnails
System Volume Information
'''.strip().split('\n')

EXCLUDE_FILENAMES = '''
desktop.ini
lock
thumbs.db
'''.strip().split('\n')

BACKUP_DIR = pathclass.Path('.\\Backup')
DB_FILE = BACKUP_DIR.with_child('backdrive.db')

DATABASE_VERSION = 1
DB_VERSION_PRAGMA = f'''
PRAGMA user_version = {DATABASE_VERSION};
'''

DB_PRAGMAS = f'''
PRAGMA cache_size = 10000;
PRAGMA foreign_keys = ON;
'''

DB_INIT = f'''
BEGIN;
{DB_PRAGMAS}
{DB_VERSION_PRAGMA}
----------------------------------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS files(
    source_path TEXT PRIMARY KEY NOT NULL,
    backup_path TEXT NOT NULL,
    size INT NOT NULL,
    mtime REAL NOT NULL,
    sha256 TEXT NOT NULL,
    copied_at INT NOT NULL
);
CREATE INDEX IF NOT EXISTS index_files_source on files(source_path);
CREATE INDEX IF NOT EXISTS index_files_backup on files(backup_path);
CREATE INDEX IF NOT EXISTS index_files_sha256 on files(sha256);
----------------------------------------------------------------------------------------------------
COMMIT;
'''
SQL_COLUMNS = sqlhelpers.extract_table_column_map(DB_INIT)

class BackdriveDB:
    def __init__(self, path, *, create):
        if create:
            path.parent.makedirs(exist_ok=True)
        else:
            path.assert_is_file()
        self.path = path
        self.sql = sqlite3.connect(path.absolute_path)
        if create:
            sqlhelpers.executescript(self.sql, DB_INIT)
        self.last_commit = 0

    def commit(self):
        self.sql.commit()
        self.last_commit = time.time()

    def cursor(self):
        return self.sql.cursor()

    def execute(self, query, bindings):
        if bindings is None:
            bindings = []
        cur = self.sql.execute(query, bindings)
        return cur

    def select(self, query, bindings=None):
        log.loud(query)
        cur = self.execute(query, bindings)
        while True:
            fetch = cur.fetchone()
            if fetch is None:
                break
            yield fetch

    def select_one(self, query, bindings=None):
        log.loud('%s %s', query, bindings)
        cur = self.execute(query, bindings)
        return cur.fetchone()

# def backup_this_script(dry_run):
#     this_script = pathclass.Path(sys.argv[0])
#     this_script_backup = pathclass.Path('D:\\Git').with_child(this_script.basename)
#     results = spinal.copy_file(
#         this_script.absolute_path,
#         progressbar=progressbars.Bar1,
#         destination=this_script_backup.absolute_path,
#         hash_class=spinal.HASH_CLASS,
#         dry_run=dry_run,
#     )
#     return results

def callback_post_file(copied):
    if not copied.written:
        return

    data = {
        'source_path': copied.source.absolute_path,
        'backup_path': copied.destination.absolute_path,
        'size': copied.written_bytes,
        'mtime': copied.source.stat.st_mtime,
        'sha256': copied.hash.hexdigest(),
        'copied_at': time.time(),
    }
    # cur = backdrivedb.execute('SELECT * FROM files WHERE source_path == ?',
    # [copied.source.absolute_path])
    # existing = cur.fetchone()
    cur = backdrivedb.cursor()

    (qmarks, bindings) = sqlhelpers.update_filler(data, where_key='source_path')
    query = f'UPDATE files {qmarks}'
    cur.execute(query, bindings)

    if cur.rowcount == 0:
        (qmarks, bindings) = sqlhelpers.insert_filler(data)
        query = f'INSERT INTO files {qmarks}'
        cur.execute(query, bindings)

    if time.time() - backdrivedb.last_commit > 30:
        backdrivedb.commit()

def look_for_renames(source_directory, destination_directory, dry_run):
    if not destination_directory.exists:
        return

    source_files = source_directory.listdir_files()
    destination_files = destination_directory.listdir_files()
    m = {}
    for file in source_files:
        m.setdefault((file.size, file.stat.st_mtime), []).append(file)

    m = {key: value for (key, value) in m.items() if len(value) == 1}

    for file in destination_files:
        match = m.get((file.size, file.stat.st_mtime))
        if not match or match[0].basename == file.basename:
            continue
        match = match[0]
        new_name = file.parent.with_child(match.basename)
        if new_name.exists:
            continue
        pipeable.stderr(f'RENAME {file.basename} -> {new_name.basename}')
        if not dry_run:
            os.rename(file, new_name)
            # query = 'select source_path, sha256 from files where backup_path = ?'
            # bindings = [file.absolute_path]
            # print(query, bindings)
            # print(backdrivedb.select_one(query, bindings))
            query = 'UPDATE files SET backup_path = ?, copied_at = ? WHERE backup_path = ?'
            bindings = [new_name.absolute_path, time.time(), file.absolute_path]
            # print(query, bindings)
            backdrivedb.execute(query, bindings)
            backdrivedb.commit()

def paths_to_bindings(paths):
    if not paths:
        raise ValueError('no paths!')
    clauses = []
    bindings = []
    for path in paths:
        path = pathclass.Path(path)
        if path.is_file:
            clauses.append('source_path == ?')
            bindings.append(path.absolute_path)
        else:
            clauses.append('source_path LIKE ?')
            bindings.append(path.absolute_path + '%')
    where = ' OR '.join(clauses)
    return (where, bindings)

def backup(
        paths,
        exclude_directories=None,
        exclude_filenames=None,
        dry_run=False,
        overwrite=spinal.OVERWRITE_OLD,
        verify_hash=False,
    ):

    # backup_this_script(dry_run=dry_run)

    paths = [p.strip() for p in paths]
    paths = [p for p in paths if p]
    paths = [p for p in paths if not p.startswith('#')]
    stop_event = threading.Event()

    errors = []
    def callback_permission_denied(exc):
        raise exc

    file_kwargs = {
        'destination_new_root': BACKUP_DIR,
        'progressbar': progressbars.Bar1,
    }
    dir_kwargs = {
        # 'bytes_per_second': 150 * bytestring.MEBIBYTE,
        'file_progressbar': progressbars.Bar1,
        'callback_permission_denied': callback_permission_denied,
        'callback_post_file': callback_post_file,
        # 'callback_pre_directory': look_for_renames,
        'destination_new_root': BACKUP_DIR,
        'dry_run': dry_run,
        'exclude_directories': exclude_directories,
        'exclude_filenames': exclude_filenames,
        # 'files_per_second': 50,
        'lock_files': False,
        'hash_class': hashlib.sha256,
        'overwrite': overwrite,
        'skip_symlinks': False,
        'stop_event': stop_event,
        'verify_hash': verify_hash,
    }

    total_copied_files = 0
    total_copied_bytes = 0
    def runner_core():
        global backdrivedb
        backdrivedb = BackdriveDB(DB_FILE, create=False)
        nonlocal total_copied_bytes
        nonlocal total_copied_files
        for path in paths:
            path = pathclass.Path(path)
            if stop_event.is_set():
                break
            if path.is_file:
                result = spinal.copy_file(path, **file_kwargs)
            elif path.is_dir:
                result = spinal.copy_directory(path, **dir_kwargs)
                total_copied_files += result.written_files
            else:
                log.fatal('%s does not exist.', path.absolute_path)
                continue
            total_copied_bytes += result.written_bytes
        backdrivedb.commit()
        return

    fatal_exc = None

    def runner():
        nonlocal fatal_exc
        try:
            runner_core()
        except Exception as exc:
            fatal_exc = exc
            return

    thread = threading.Thread(target=runner, daemon=True)
    thread.start()

    def join(sleepy):
        # Neither thread.join nor event.wait can be interrupted by ctrl-c on
        # Windows, even with a timeout parameter. Poll looping is the only
        # option for responsive kbinterrupt.
        while thread.is_alive():
            time.sleep(sleepy)

    try:
        join(2)
    except KeyboardInterrupt:
        pipeable.stderr('\nFinishing current file, then stopping.\nPress again to stop now.\n')
        stop_event.set()
        try:
            join(0.1)
        except KeyboardInterrupt:
            pipeable.stderr('\nStopping now.\n')
            return 1

    for error in errors:
        log.warning(error)

    if fatal_exc:
        raise fatal_exc

    return dotdict.DotDict(
        total_copied_bytes=total_copied_bytes,
        total_copied_files=total_copied_files,
    )

def hashcheck(paths):
    backdrivedb = BackdriveDB(DB_FILE, create=False)
    if paths is None:
        query = 'SELECT source_path, size, sha256 FROM files ORDER BY copied_at ASC'
        bindings = []
    else:
        (where, bindings) = paths_to_bindings(paths)
        query = f'SELECT source_path, size, sha256 FROM files WHERE {where} ORDER BY backup_path ASC'

    successes = 0
    failures = 0
    for (source, size, sha) in backdrivedb.select(query, bindings):
        if not os.path.isfile(source):
            log.warning(f'{source} is not a file.')
            continue
        try:
            spinal.verify_hash(
                source,
                hash_class=hashlib.sha256,
                known_hash=sha,
                known_size=size,
                progressbar=progressbars.Bar1,
            )
        except spinal.HashVerificationFailed as exc:
            log.warning('%s failed hash verification: %s', source, exc)
            failures += 1
        else:
            successes += 1

        now = time.time()
        backdrivedb.execute('UPDATE files SET copied_at = ? WHERE source_path == ?', [now, source])
        if now - backdrivedb.last_commit > 30:
            backdrivedb.commit()

    total = successes + failures
    log.info('Verified %d files with %s sucesses and %s failures.', total, successes, failures)

    backdrivedb.commit()

    return dotdict.DotDict(
        failures=failures,
        successes=successes,
    )

def restore(paths, dry_run=False):
    backdrivedb = BackdriveDB(DB_FILE, create=False)
    if paths is None:
        query = 'SELECT source_path, backup_path FROM files ORDER BY backup_path ASC'
        bindings = []
    else:
        (where, bindings) = paths_to_bindings(paths)
        query = f'SELECT source_path, backup_path FROM files WHERE {where} ORDER BY backup_path ASC'

    for (source, backup) in backdrivedb.select(query, bindings):
        if os.path.exists(backup) and not os.path.exists(source):
            pipeable.stdout(backup)
            if not dry_run:
                pass

def stale(paths, dry_run=False, recycle=False):
    backdrivedb = BackdriveDB(DB_FILE, create=False)
    if paths is None:
        query = 'SELECT source_path, backup_path FROM files ORDER BY backup_path ASC'
        bindings = []
    else:
        (where, bindings) = paths_to_bindings(paths)
        query = f'SELECT source_path, backup_path FROM files WHERE {where} ORDER BY backup_path ASC'

    for (source, backup) in backdrivedb.select(query, bindings):
        backup_exists = os.path.exists(backup)
        if not backup_exists and not dry_run:
            log.info(f'Removing row {backup}')
            backdrivedb.execute('DELETE FROM files WHERE backup_path == ?', [backup])
            continue
        source_exists = os.path.exists(source)
        if backup_exists and not source_exists:
            pipeable.stdout(backup)

    backdrivedb.commit()

# ARGPARSE #########################################################################################

def init_argparse(args):
    backdrivedb = BackdriveDB(DB_FILE, create=True)
    pipeable.stdout(backdrivedb.path.absolute_path)

def backup_argparse(args):
    overwrite = {
        'all': spinal.OVERWRITE_ALL,
        'none': None,
        'old': spinal.OVERWRITE_OLD,
        spinal.OVERWRITE_ALL: spinal.OVERWRITE_ALL,
        spinal.OVERWRITE_OLD: spinal.OVERWRITE_OLD,
    }
    try:
        overwrite = overwrite[args.overwrite]
    except KeyError:
        pipeable.stderr('--overwrite should be "none", "old", or "all".')
        return 1

    status = backup(
        paths=args.paths or PATHS,
        dry_run=args.dry_run,
        exclude_directories=EXCLUDE_DIRECTORIES,
        exclude_filenames=EXCLUDE_FILENAMES,
        overwrite=overwrite,
        verify_hash=args.verify_hash,
    )

    if isinstance(status, int):
        return status

    log.info(f'Backup finished, having copied {status.total_copied_files} files, {bytestring.bytestring(status.total_copied_bytes)}.')
    return 0

def hashcheck_argparse(args):
    status = hashcheck(paths=args.paths)
    if status.failures > 0:
        return 1
    return 0

def restore_argparse(args):
    restore(paths=args.paths)
    return 0

def stale_argparse(args):
    stale(paths=args.paths)
    return 0

@operatornotify.main_decorator(subject='backdrive')
@vlogging.main_decorator(log=log)
def main(argv):
    try:
        import backdrive_config
        PATHS.extend(backdrive_config.PATHS)
        EXCLUDE_DIRECTORIES.extend(backdrive_config.EXCLUDE_DIRECTORIES)
        EXCLUDE_FILENAMES.extend(backdrive_config.EXCLUDE_FILENAMES)
    except ImportError:
        log.warning('No backdrive_config here.')

    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers()

    p_init = subparsers.add_parser(
        'init',
        description='''
        Create a new backup database.
        ''',
    )
    p_init.set_defaults(func=init_argparse)

    p_backup = subparsers.add_parser(
        'backup',
        description='''
        Back up your files!
        ''',
    )
    p_backup.add_argument(
        'paths',
        nargs='*',
        help='''
        You may provide paths here to backup a specific file or folder, ignoring
        your backdrive_config.PATHS.
        If no paths are provided here, we will backup all of the paths in your
        backdrive_config.PATHS.

        In both cases, your EXCLUDE_DIRECTORIES and EXCLUDE_FILENAMES are used.
        ''',
    )
    p_backup.add_argument('--dry', dest='dry_run', action='store_true')
    p_backup.add_argument(
        '--overwrite',
        default=spinal.OVERWRITE_OLD,
        help='''
        Should the program overwrite files that already exist in the backup
        location? Available values are 'all', 'old', or 'none'.
        'all' will overwrite all existing files.
        'old' will overwrite existing files only if they have an mtime that is
            older than the source file.
        'none' will not overwrite any existing files and therefore you may not
            have the latest copy.
        ''',
    )
    p_backup.add_argument(
        '--verify',
        dest='verify_hash',
        action='store_true',
        help='''
        If provided, the program will read back the copied files to make sure
        they match the hash that was computed during the copy.
        ''',
    )
    p_backup.set_defaults(func=backup_argparse)

    p_hashcheck = subparsers.add_parser(
        'hashcheck',
        description='''
        Check files in the source directory to make sure they still match their
        previously computed hash.
        ''',
    )
    p_hashcheck.add_argument('paths', nargs='*', default=None)
    p_hashcheck.set_defaults(func=hashcheck_argparse)

    p_restore = subparsers.add_parser(
        'restore',
        description='''
        Copy files from the backup directory into the source directory.
        ''',
    )
    p_restore.add_argument('paths', nargs='*', default=None)
    p_restore.add_argument('--dry_run', action='store_true')
    p_restore.set_defaults(func=restore_argparse)

    p_stale = subparsers.add_parser(
        'stale',
        description='''
        Check for files in the backup database that no longer exist in the
        source directory.

        If the database contains paths that no longer exist in the backup
        folder, they will be removed from the database.
        ''',
    )
    p_stale.add_argument('paths', nargs='*', default=None)
    p_stale.set_defaults(func=stale_argparse)

    return betterhelp.go(parser, argv)

if __name__ == '__main__':
    raise SystemExit(main(sys.argv[1:]))
