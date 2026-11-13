"""Static ordering contracts for the shipped examples; never invokes systemd.

Only Requires, After, Before and RequiresMountsFor in [Unit] are modeled.
Edges describe reverse startup order when both units stop. They do not prove
that a stop transaction succeeds, or qualify shutdown storms or real devices.
"""
from collections import defaultdict
from pathlib import Path
import re


DAEMON = 'ublk-loop@0.service'
MOUNT = 'srv-ublk0.mount'
SERVICE_FILE = 'examples/systemd/ublk-loop@.service'
MOUNT_FILE = 'examples/systemd/srv-ublk0.mount'
README = 'examples/ublk-loop/README.md'
GUIDE = 'site/content/go-ublk/deployment.md'
SOURCE_FILES = (SERVICE_FILE, MOUNT_FILE, README, GUIDE)
DIRECTIVES = {'Requires', 'After', 'Before', 'RequiresMountsFor'}


def parse_unit(source):
    """Read the dependency subset, including repeated assignments and resets.

    This intentionally is not a general unit-file interpreter. The examples
    use whitespace-separated names and paths without quoting or specifiers.
    Reject unsupported dependency syntax instead of silently proving it.
    """
    result = defaultdict(list)
    section = None
    pending = ''
    for raw in source.splitlines():
        line = raw.strip()
        if not line or line.startswith(('#', ';')):
            continue
        line = pending + line
        if line.endswith('\\'):
            pending = line[:-1] + ' '
            continue
        pending = ''
        if line.startswith('[') and line.endswith(']'):
            section = line[1:-1]
        elif section == 'Unit' and '=' in line:
            key, value = (part.strip() for part in line.split('=', 1))
            if key in DIRECTIVES:
                if not value:
                    result[key].clear()
                else:
                    tokens = value.split()
                    if any(not re.fullmatch(r'[-A-Za-z0-9_@./:]+', t) for t in tokens):
                        raise ValueError('unsupported dependency syntax: ' + line)
                    result[key].extend(tokens)
    if pending:
        raise ValueError('unfinished dependency continuation')
    return dict(result)


def shutdown_edges(units):
    """Requires alone adds no ordering; After/Before reverse at shutdown."""
    edges = set()
    for name, directives in units.items():
        edges.update((name, other) for other in directives.get('After', []))
        edges.update((other, name) for other in directives.get('Before', []))
    return edges


def check_acyclic(edges, edge_sources=None):
    """Reject any directed cycle, retaining its shutdown path for diagnosis."""
    graph = defaultdict(set)
    for before, after in edges:
        graph[before].add(after)
    complete = set()
    active = {}
    path = []

    def visit(unit):
        if unit in active:
            cycle = path[active[unit]:] + [unit]
            labels = sorted({label for edge in zip(cycle, cycle[1:])
                             for label in (edge_sources or {}).get(edge, ())})
            detail = '\n' + '\n'.join(labels) if labels else ''
            raise ValueError('shutdown ordering cycle: ' + ' -> '.join(cycle) + detail)
        if unit in complete:
            return
        active[unit] = len(path)
        path.append(unit)
        for following in sorted(graph.get(unit, ())):
            visit(following)
        path.pop()
        del active[unit]
        complete.add(unit)

    for unit in sorted(graph):
        visit(unit)


def dependency_graph(units, source_paths):
    """Expand the bounded mount scope for real units and documented examples.

    RequiresMountsFor implies Requires and After. The backing path is an
    explicitly external aggregate; it does not name a shipped mount unit.
    """
    mount_for = {'/srv/ublk0': MOUNT, '/var/lib/ublk': 'mounts-for:/var/lib/ublk'}
    edges = shutdown_edges(units)
    requirements = set()
    records = []
    edge_sources = defaultdict(set)
    for name, directives in units.items():
        for key in sorted(DIRECTIVES):
            for value in sorted(set(directives.get(key, []))):
                label = f'{source_paths[name]}: {key}={value} ({name})'
                target = value
                if key == 'RequiresMountsFor':
                    if value not in mount_for:
                        raise ValueError(f'unsupported mount path scope: {value}\n{label}')
                    target = mount_for[value]
                records.append(dict(unit=name, source=source_paths[name], directive=key,
                                    value=value, target=target))
                if key in ('Requires', 'RequiresMountsFor'):
                    requirements.add((name, target))
                if key in ('After', 'RequiresMountsFor'):
                    edges.add((name, target))
                    edge_sources[name, target].add(label)
                elif key == 'Before':
                    edge_sources[target, name].add(label)
    return edges, requirements, records, edge_sources


def check_sources(sources):
    """Validate actual units plus the two documented RequiresMountsFor uses.

    The guide is linked from the example README. Documentation-only consumers
    are labeled explicitly; no service or backing mount is claimed to ship.
    """
    for path in SOURCE_FILES:
        if path not in sources:
            raise ValueError('missing required source: ' + path)
    units = {DAEMON: parse_unit(sources[SERVICE_FILE]),
             MOUNT: parse_unit(sources[MOUNT_FILE])}
    for name, directives in units.items():
        for required in directives.get('Requires', []):
            if required not in units:
                raise ValueError('missing required unit: ' + required)

    contracts = [
        (MOUNT, 'Requires', DAEMON),
        (MOUNT, 'After', DAEMON),
        (MOUNT, 'Before', 'user.slice'),
        (MOUNT, 'Before', 'umount.target'),
        (DAEMON, 'Before', 'umount.target'),
        (DAEMON, 'After', 'local-fs.target'),
        (DAEMON, 'After', 'systemd-modules-load.service'),
    ]
    for name, key, value in contracts:
        if value not in units[name].get(key, []):
            raise ValueError(f'missing documented edge: {name} {key}={value}')

    if '../../site/content/go-ublk/deployment.md' not in sources[README]:
        raise ValueError('missing ordering guide link in README')
    paths = set(re.findall(r'`RequiresMountsFor=(/[-A-Za-z0-9_/]+)`', sources[GUIDE]))
    for path in ('/srv/ublk0', '/var/lib/ublk'):
        if path not in paths:
            raise ValueError('missing documented edge: RequiresMountsFor=' + path)

    documented = {
        'documented-consumer.service': parse_unit('[Unit]\nRequiresMountsFor=/srv/ublk0'),
        'documented-backing-daemon.service': parse_unit('[Unit]\nRequiresMountsFor=/var/lib/ublk'),
    }
    edges, requirements, records, labels = dependency_graph(
        units, {DAEMON: SERVICE_FILE, MOUNT: MOUNT_FILE})
    doc_edges, doc_requirements, doc_records, doc_labels = dependency_graph(
        documented, {name: GUIDE + ' (documentation only)' for name in documented})
    for edge, sources in doc_labels.items():
        labels[edge].update(sources)
    check_acyclic(edges | doc_edges, labels)
    return {
        'unit_shutdown_edges': sorted(map(list, edges)),
        'unit_requirements': sorted(map(list, requirements)),
        'unit_dependency_sources': records,
        'documented_shutdown_edges': sorted(map(list, doc_edges)),
        'documented_requirements': sorted(map(list, doc_requirements)),
        'documented_dependency_sources': doc_records,
        'contracts': [dict(unit=n, directive=k, value=v) for n, k, v in contracts],
        'qualification': 'Static source relationships only; no shutdown-storm or device qualification.',
    }


def read_sources(root):
    return {path: (Path(root) / path).read_text() for path in SOURCE_FILES
            if (Path(root) / path).is_file()}
