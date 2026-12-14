#!/usr/bin/env python3
"""Verify the runtime OCI content and its per-platform BuildKit source statements."""
import argparse
import hashlib
import json
import re
import tarfile

PLATFORMS = {'amd64', 'arm64'}
PROVENANCE_TYPES = {'https://slsa.dev/provenance/v0.2', 'https://slsa.dev/provenance/v1'}


def verify(archive, commit):
    if not re.fullmatch(r'[0-9a-f]{40}', commit):
        raise ValueError('expected a full source commit')

    members = {}
    for member in archive.getmembers():
        members.setdefault(member.name, []).append(member)

    def archive_member(name):
        matches = members.get(name, [])
        if len(matches) != 1 or not matches[0].isfile():
            raise ValueError('missing or ambiguous OCI member: ' + name)
        return matches[0]

    def read(name):
        member = archive_member(name)
        if member.size > 16 * 1024 * 1024:
            raise ValueError('oversized OCI JSON: ' + name)
        with archive.extractfile(member) as body:
            return body.read()

    def blob_name(digest):
        if not re.fullmatch(r'sha256:[0-9a-f]{64}', digest):
            raise ValueError('invalid OCI digest')
        return 'blobs/sha256/' + digest.removeprefix('sha256:')

    def blob(digest):
        data = read(blob_name(digest))
        if 'sha256:' + hashlib.sha256(data).hexdigest() != digest:
            raise ValueError('OCI JSON digest mismatch: ' + digest)
        return json.loads(data)

    verified_layers = set()

    def verify_layer(digest):
        if digest in verified_layers:
            return
        with archive.extractfile(archive_member(blob_name(digest))) as body:
            actual = hashlib.file_digest(body, 'sha256').hexdigest()
        if 'sha256:' + actual != digest:
            raise ValueError('OCI layer digest mismatch: ' + digest)
        verified_layers.add(digest)

    layout_bytes = read('index.json')
    descriptors = json.loads(layout_bytes)['manifests']
    index_digest = 'sha256:' + hashlib.sha256(layout_bytes).hexdigest()
    if (len(descriptors) == 1 and
            descriptors[0].get('mediaType') == 'application/vnd.oci.image.index.v1+json'):
        index_digest = descriptors[0]['digest']
        descriptors = blob(index_digest)['manifests']
    runtime = {}
    architectures = set()
    for descriptor in descriptors:
        platform = descriptor.get('platform') or {}
        annotations = descriptor.get('annotations') or {}
        if annotations.get('vnd.docker.reference.type') == 'attestation-manifest':
            if platform.get('os') != 'unknown' or platform.get('architecture') != 'unknown':
                raise ValueError('OCI attestation must not declare a runnable platform')
            continue
        if platform.get('os') != 'linux':
            raise ValueError('unexpected runtime platform: ' + str(platform))
        arch = platform.get('architecture')
        digest = descriptor['digest']
        if arch not in PLATFORMS or arch in architectures or digest in runtime:
            raise ValueError('duplicate or unexpected runtime architecture')
        runtime[digest] = arch
        architectures.add(arch)
        manifest = blob(digest)
        config = blob(manifest['config']['digest'])
        if config.get('os') != 'linux' or config.get('architecture') != arch:
            raise ValueError('OCI config platform does not match linux/' + arch)
        for layer in manifest['layers']:
            verify_layer(layer['digest'])
    if architectures != PLATFORMS:
        raise ValueError('expected exactly linux/amd64 and linux/arm64')

    verified = {}
    for descriptor in descriptors:
        annotations = descriptor.get('annotations') or {}
        if annotations.get('vnd.docker.reference.type') != 'attestation-manifest':
            continue
        target = annotations.get('vnd.docker.reference.digest')
        if target not in runtime:
            raise ValueError('attestation references an unknown runtime manifest')
        attestation = blob(descriptor['digest'])
        blob(attestation['config']['digest'])
        for layer in attestation['layers']:
            statement = blob(layer['digest'])
            if statement.get('predicateType') not in PROVENANCE_TYPES:
                continue
            if target in verified:
                raise ValueError('ambiguous BuildKit provenance for ' + runtime[target])
            subjects = [item.get('digest', {}).get('sha256') for item in statement['subject']]
            if subjects != [target.removeprefix('sha256:')]:
                raise ValueError('provenance subject does not bind to ' + runtime[target])
            predicate = statement['predicate']
            if statement['predicateType'].endswith('/v1'):
                external = predicate['buildDefinition']['externalParameters']
                request = external['request']
                args = (request.get('root') or {}).get('request', request)['args']
                outer_args = request.get('args', {})
            else:
                invocation = predicate['invocation']
                args = invocation['parameters']['args']
                outer_args = args
                if 'vcs:revision' not in args:
                    args = {**args, 'vcs:revision': invocation.get('environment', {}).get('vcs:revision')}
            if (args.get('vcs:revision') != commit or args.get('build-arg:COMMIT') != commit
                    or outer_args.get('build-arg:COMMIT', commit) != commit):
                raise ValueError('provenance source or COMMIT does not match ' + runtime[target])
            verified[target] = runtime[target]
    if set(verified) != set(runtime):
        raise ValueError('missing platform BuildKit provenance')
    return {
        'index_digest': index_digest,
        'platforms': {arch: digest for digest, arch in sorted(verified.items())},
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('archive')
    parser.add_argument('commit')
    args = parser.parse_args()
    try:
        with tarfile.open(args.archive) as source:
            print(json.dumps(verify(source, args.commit), sort_keys=True))
    except (ValueError, KeyError, TypeError, OSError, tarfile.TarError) as error:
        parser.exit(1, f'BuildKit provenance not verified: {error}\n')


if __name__ == '__main__':
    main()
