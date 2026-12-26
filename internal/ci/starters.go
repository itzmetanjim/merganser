package ci

var starters = []Starter{
	{"Go", "Vet, build and test a Go module.", "test.yml", `name: Test
on:
  push:
    branches: [$BRANCH]
  pull_request:

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - uses: actions/setup-go@v6
        with:
          go-version-file: go.mod
      - run: go vet ./...
      - run: go test ./...
`},
	{"Node.js", "Install packages, build and test.", "test.yml", `name: Test
on:
  push:
    branches: [$BRANCH]
  pull_request:

jobs:
  test:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        node: [22, 24]
    steps:
      - uses: actions/checkout@v6
      - uses: actions/setup-node@v6
        with:
          node-version: ${{ matrix.node }}
          cache: npm
      - run: npm ci
      - run: npm run build --if-present
      - run: npm test
`},
	{"Python", "Install a project and run pytest.", "test.yml", `name: Test
on:
  push:
    branches: [$BRANCH]
  pull_request:

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - uses: actions/setup-python@v6
        with:
          python-version: "3.13"
      - run: pip install -e . pytest
      - run: pytest
`},
	{"Rust", "Build and test with Cargo, with a cache.", "test.yml", `name: Test
on:
  push:
    branches: [$BRANCH]
  pull_request:

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - uses: actions/cache@v5
        with:
          path: |
            ~/.cargo/registry
            target
          key: cargo-${{ hashFiles('**/Cargo.lock') }}
          restore-keys: cargo-
      - run: cargo test --all
`},
	{"Site", "Publish a directory as the site of this repository.", "site.yml", `name: Site
on:
  push:
    branches: [$BRANCH]
  workflow_dispatch:

permissions:
  contents: read
  pages: write
  id-token: write

concurrency:
  group: site
  cancel-in-progress: true

jobs:
  publish:
    runs-on: ubuntu-latest
    environment:
      name: pages
      url: ${{ steps.publish.outputs.page_url }}
    steps:
      - uses: actions/checkout@v6
      - uses: actions/configure-pages@v5
      - uses: actions/upload-pages-artifact@v4
        with:
          path: site
      - id: publish
        uses: actions/deploy-pages@v4
`},
	{"Every night", "Something that runs by the clock.", "nightly.yml", `name: Nightly
on:
  schedule:
    - cron: "17 3 * * *"
  workflow_dispatch:

jobs:
  nightly:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - run: ./scripts/nightly.sh
`},
	{"From scratch", "The least that a workflow needs.", "main.yml", `name: Main
on: [push, workflow_dispatch]

jobs:
  hello:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - run: echo "Hello from $GITHUB_REPOSITORY"
`},
}
