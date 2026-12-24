#!/usr/bin/env python3
"""Lightweight, zero-dependency soak test driver for Viya (Python 3.6+ stdlib)."""
import argparse
import concurrent.futures
import http.cookiejar
import json
import sys
import threading
import time
import urllib.error
import urllib.request


def percentile(values, p):
    if not values:
        return 0.0
    ordered = sorted(values)
    idx = int(round((len(ordered) - 1) * p))
    return ordered[idx] * 1000.0


def login(base_url, username, password):
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
    data = json.dumps({'username': username, 'password': password}).encode('utf-8')
    req = urllib.request.Request(
        base_url.rstrip('/') + '/api/v1/auth/login',
        data=data,
        headers={'Content-Type': 'application/json', 'Origin': base_url.rstrip('/')},
        method='POST',
    )
    with opener.open(req, timeout=10) as resp:
        if resp.status != 200:
            raise RuntimeError('login failed with status %d' % resp.status)
    return opener


def run_soak(args):
    base = args.url.rstrip('/')
    opener = login(base, args.username, args.password)
    endpoints = [
        (base + '/api/v1/health', None),
        (base + '/api/v1/proxy-hosts', None),
        (base + '/api/v1/system-metrics', None),
        (base + '/api/v1/caddy/engine', None),
        (base + '/api/v1/logs/program', None),
    ]
    if args.proxy_url:
        hdrs = {'Host': args.proxy_host} if args.proxy_host else None
        endpoints.append((args.proxy_url, hdrs))

    deadline = time.monotonic() + args.duration
    lock = threading.Lock()
    latencies = []
    ok_count = 0
    err_count = 0
    sample_errors = []

    def worker(worker_id):
        nonlocal ok_count, err_count
        idx = worker_id
        while time.monotonic() < deadline:
            url, hdrs = endpoints[idx % len(endpoints)]
            idx += 1
            req = urllib.request.Request(url, headers=hdrs or {})
            started = time.monotonic()
            try:
                with opener.open(req, timeout=10) as resp:
                    resp.read(65536)
                    elapsed = time.monotonic() - started
                    with lock:
                        latencies.append(elapsed)
                        if 200 <= resp.status < 400:
                            ok_count += 1
                        else:
                            err_count += 1
                            if len(sample_errors) < 5:
                                sample_errors.append('%s -> %d' % (url, resp.status))
            except Exception as exc:
                with lock:
                    err_count += 1
                    if len(sample_errors) < 5:
                        sample_errors.append('%s -> %s' % (url, exc))
            if args.interval > 0:
                time.sleep(args.interval)

    with concurrent.futures.ThreadPoolExecutor(max_workers=args.concurrency) as pool:
        futs = [pool.submit(worker, i) for i in range(args.concurrency)]
        for fut in futs:
            fut.result()

    total = ok_count + err_count
    summary = {
        'url': base,
        'duration_s': args.duration,
        'concurrency': args.concurrency,
        'requests': total,
        'ok': ok_count,
        'errors': err_count,
        'p50_ms': round(percentile(latencies, 0.50), 2),
        'p95_ms': round(percentile(latencies, 0.95), 2),
        'p99_ms': round(percentile(latencies, 0.99), 2),
        'sample_errors': sample_errors,
    }
    print(json.dumps(summary, indent=2))
    return 0 if err_count == 0 and total > 0 else 1


def main():
    parser = argparse.ArgumentParser(description='Viya HTTP soak test')
    parser.add_argument('--url', required=True, help='Panel base URL')
    parser.add_argument('--username', default='admin')
    parser.add_argument('--password', required=True)
    parser.add_argument('--duration', type=int, default=60)
    parser.add_argument('--concurrency', type=int, default=4)
    parser.add_argument('--interval', type=float, default=0.05)
    parser.add_argument('--proxy-url', default='')
    parser.add_argument('--proxy-host', default='')
    sys.exit(run_soak(parser.parse_args()))


if __name__ == '__main__':
    main()
