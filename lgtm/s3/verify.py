"""Kind 验收。只写入合成 OTLP 数据，不重启应用或修改配置。"""
import argparse
import json
from pathlib import Path
import re
import secrets
import subprocess
import time


def kub(*args, data=None):
    return subprocess.run(
        ['kubectl', '--context', options.context, '-n', 'lgtm', 'exec', '-i', *args],
        input=data, stdout=subprocess.PIPE, encoding='utf-8', check=True
    ).stdout.strip()


def probe(action, marker):
    js = Path(__file__).with_name('probe.cjs').read_text(encoding='utf-8')
    print(kub('s3-hot-0', '--', 'node', '-', action, *marker, data=js), flush=True)


def inventory():
    script = """
        set -eu
        export HOME=$(mktemp -d)
        trap 'rm -rf "$HOME"' EXIT
        rc alias set store http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY" --bucket-lookup path >/dev/null
        rc ls --json --recursive "store/$1"
    """
    for app in ('loki', 'tempo'):
        for tier in ('hot', 'cold'):
            bucket = app + '-' + tier
            listing = json.loads(kub('s3-' + tier + '-0', '--', 'sh', '-c', script, 'sh', bucket))
            items = [o for o in listing['items'] if not o['is_dir']]
            print(bucket, len(items), 'objects', '(partial)' if listing.get('truncated') else '')
            for item in items:
                print(item['storage_class'], item['size_bytes'], item['key'])


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['smoke', 'read', 'inventory'])
    parser.add_argument('--marker', nargs=2, metavar=('TRACE_ID', 'UNIX_MS'))
    parser.add_argument('--context', default='kind-kind-cluster')
    options = parser.parse_args()
    if not options.context.startswith('kind-'):
        parser.error('Only a local kind context is supported')
    if options.action == 'read':
        if (not options.marker or not re.fullmatch('[a-f0-9]{32}', options.marker[0])
                or not options.marker[1].isdigit()):
            parser.error('read requires --marker TRACE_ID UNIX_MS')
        probe('read', options.marker)
    elif options.action == 'inventory':
        inventory()
    else:
        marker = [secrets.token_hex(16), str(time.time_ns() // 1000000)]
        print('Marker:', *marker, flush=True)
        probe('write', marker)
        # The collector batches for up to 5 seconds.
        time.sleep(7)
        for attempt in range(10):
            try:
                probe('read', marker)
                break
            except subprocess.CalledProcessError:
                if attempt == 9:
                    raise
                time.sleep(4)
