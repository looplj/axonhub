"""Aggregate five independent raw/candidate pairs; never pool per-run percentiles."""
import json
import statistics
import sys
from collections import defaultdict
from pathlib import Path


def summarize(folder, series):
    values = defaultdict(list)
    for run in range(1, 6):
        for mode in ('raw', 'candidate'):
            file = folder / f'{series}-{run}-{mode}.log'
            lines = file.read_text().splitlines()
            if not lines or lines[-1] != 'PASS':
                raise ValueError(f'incomplete run {file}')
            for line in lines:
                tag, *parts = line.split() or ['']
                if tag not in ('CDC_RESULT', 'CDC_COST', 'CDC_SPACE', 'CDC_RELATION'):
                    continue
                row = dict(pair.split('=', 1) for pair in parts)
                if row.pop('mode') != mode or row.get('errors', '0') != '0':
                    raise ValueError(f'mismatched mode or errors in {file}')
                reuse = row.pop('target_reuse_pct')
                phase = row.pop('phase', row.pop('table', 'space'))
                for key, value in row.items():
                    if key != 'rep':
                        values[f'{reuse}/{phase}/{key}/{mode}'].append(float(value))
    result = {}
    for key, samples in values.items():
        if len(samples) != 5:
            raise ValueError(f'incomplete metric {key}')
        result[key] = [min(samples), statistics.median(samples), max(samples)]
    for reuse in ('0', '50', '90', '99', '100'):
        for metric in ('save/raw_bytes', 'save/hits', 'space/distinct_chunks', 'space/refs'):
            prefix = f'{reuse}/{metric}/'
            if result[prefix+'raw'] != result[prefix+'candidate']:
                raise ValueError(f'unpaired {prefix}')
    return result


if __name__ == '__main__':
    print(json.dumps(summarize(Path(sys.argv[1]), sys.argv[2]), sort_keys=True, indent=2))
