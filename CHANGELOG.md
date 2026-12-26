# Changelog

## [0.3.1](https://github.com/brc-dd/gh-bump/compare/v0.3.0...v0.3.1) (2026-12-26)

### Bug Fixes

- **release:** skip pre-existing tags without a GitHub Release ([#8](https://github.com/brc-dd/gh-bump/issues/8)) ([a6223bf](https://github.com/brc-dd/gh-bump/commit/a6223bf5144396d6505eaf4f0d443a67e77035992c7c8e35b8e09e811865f77e))

## [0.3.0](https://github.com/brc-dd/gh-bump/compare/v0.2.0...v0.3.0) (2026-12-22)

### Features

- **release:** wait for configured workflows and emit dry-run outputs ([558b21d](https://github.com/brc-dd/gh-bump/commit/558b21d378b34a32d0739aeae4b61c1998f1cfab93a45ffc7ea7e133bfdbaebf))

## [0.2.0](https://github.com/brc-dd/gh-bump/compare/v0.1.3...v0.2.0) (2026-12-22)

### Features

- **action:** pin binary version, add pr-args/release-args, and drop reusable workflow ([1d6659d](https://github.com/brc-dd/gh-bump/commit/1d6659d0506680314312087bad20c6bf945f0edaed7b21450210e597a1b71927))
- **config:** add globs, depends_on, shared-tag fixed groups, and channel overrides ([2f72d54](https://github.com/brc-dd/gh-bump/commit/2f72d5417ab45626276fb2319058eed0773e610088be09189d5506bd2a40788f))
- **release:** add extended --bump, annotated tags, dependency bumps, and minimal PR flow ([efb2cea](https://github.com/brc-dd/gh-bump/commit/efb2cea2a2b6721226a69530da78b48d1280819f702ddccd927b9d4a64ff14d6))

### Bug Fixes

- **changelog:** improve breaking links, URL shortening, escaping, and splicing ([683af97](https://github.com/brc-dd/gh-bump/commit/683af979e7c097fe3d6f651e132bda32a1ae8d8070e138cd309c2ee709407cbe))
- **commit:** handle indented code fences and multi-line HTML comments ([a582bec](https://github.com/brc-dd/gh-bump/commit/a582bec13ec5abc51a08aa0e592742b75fc7f3173fdca3a030e06fb22ce25d07))
- **versionfile:** reject duplicate keys and multi-doc YAML, allow v-prefixed annotations ([a99359d](https://github.com/brc-dd/gh-bump/commit/a99359da20240c3d653ee256aeb3055f83170c95346604efee2b876398e1fe69))

## [0.1.3](https://github.com/brc-dd/gh-bump/compare/v0.1.2...v0.1.3) (2026-12-22)

### Bug Fixes

- match draft releases by name and send tag_name when publishing ([d8fcf99](https://github.com/brc-dd/gh-bump/commit/d8fcf9913a4359f058741f9d1e8131e8a2093140f844ac343986842f984c7503))

## [0.1.2](https://github.com/brc-dd/gh-bump/compare/v0.1.1...v0.1.2) (2026-12-22)

### Bug Fixes

- upload precompiled binaries directly to gh-bump draft release ([d330bf1](https://github.com/brc-dd/gh-bump/commit/d330bf1e1196b02f8af108b38f994d23652b2a0c75ad07688584d833370c12fb))

## [0.1.1](https://github.com/brc-dd/gh-bump/compare/v0.1.0...v0.1.1) (2026-12-22)

### Bug Fixes

- publish draft release after precompiling binaries for immutable releases ([b14599c](https://github.com/brc-dd/gh-bump/commit/b14599ce20b183be2c96e110d9ddca6632e9309bb702a19e117d5e4da5edb9dd))

## 0.1.0 (2026-12-22)

### Features

- add CLI commands including init ([acd5158](https://github.com/brc-dd/gh-bump/commit/acd5158338908c4d0c8cc8315dee96653b3014f307448000e7c7d06c279a192d))
- add release planner, PR runner, publisher, and hooks ([0e842e3](https://github.com/brc-dd/gh-bump/commit/0e842e3be281e919753956ae4245b47b917417e87bdc95b215640f2462845c2d))
- add version, commit, and changelog packages ([dfe41ad](https://github.com/brc-dd/gh-bump/commit/dfe41ad2d5e489496b2d5ca5b84887ed91d1934ffb74fc85955b688aee03d948))
- add versionfile, git, github client, and config packages ([54a75c3](https://github.com/brc-dd/gh-bump/commit/54a75c3ca378d0100bb04b9a21f8e4c8f36a414984d0721ab63981d3c0337ea1))
