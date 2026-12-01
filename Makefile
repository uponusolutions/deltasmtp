test:
	go test ./...

# TestMailerAllocs is skipped with the race detector (it allocates by itself),
# so it runs once more without.
race:
	go test  ./... -race
	go test ./benchmark -run '^TestMailerAllocs$$' -count=1
	cd otelsmtp && go test ./... -race
	cd examples/otel && go vet ./...
	cd benchmark/compare && go vet ./...

cover:
	go test ./... -tags cover -race -coverprofile=coverage.out
	go tool -modfile=go.tool.mod cover -html=coverage.out -o coverage.html

# The Go files of the repository, tracked and new ones. Files deleted but still in
# the index (e.g. an unstaged rename) are skipped, gopls fails on a missing file.
GO_FILES = $(shell git ls-files --cached --others --exclude-standard '*.go' ':!:benchmark/compare/*' \
	| while read -r f; do [ -f "$$f" ] && echo "$$f"; done)

# gopls check runs the gopls analyzers as shown by editors, golangci-lint can't run
# them. -severity=hint includes the modernize suggestions, the default only reports warnings.
# gopls has its own tool module, it needs another golang.org/x/tools than golangci-lint.
lint:
	echo "Linting go"
	go tool -modfile=go.tool.mod golangci-lint run
	cd otelsmtp && go tool -modfile=../go.tool.mod golangci-lint run
	cd examples/otel && go tool -modfile=../../go.tool.mod golangci-lint run
	out=$$(go tool -modfile=go.gopls.mod gopls check -severity=hint $(GO_FILES)) && \
		if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

benchlog:
	GOMAXPROCS=1 go test ./benchmark -bench . -benchmem -count=10 -run ^$$ | tee .bench/$$(date +%Y%m%dT%H%M%S).txt

BENCH	?= .
TIME	?= 1s

bench:
	GOMAXPROCS=1 go test ./benchmark -bench '$(BENCH)' -vet=off -benchmem -benchtime=$(TIME) -run ^$$

bench-mailer:
	GOMAXPROCS=1 go test ./benchmark -bench 'Mailer/$(BENCH)' -benchmem -benchtime=$(TIME) -run ^$$

bench-dot:
	GOMAXPROCS=1 go test ./benchmark -bench 'Dot/$(BENCH)' -benchmem -benchtime=$(TIME) -run ^$$

# Compares deltasmtp with github.com/emersion/go-smtp, a separate module so
# go-smtp never becomes a dependency of deltasmtp.
bench-compare:
	cd benchmark/compare && go test . -bench '$(BENCH)' -benchmem -benchtime=$(TIME) -run ^$$

stats:
	go tool -modfile=go.tool.mod benchstat .bench/*.txt

pprof:
	go test ./benchmark -bench '$(BENCH)' -benchtime=$(TIME) -run ^$$ -cpuprofile cpu.pprof -memprofile mem.pprof

pprof-cpu:
	go tool pprof -http=":8000" cpu.pprof

pprof-mem:
	go tool pprof -http=":8000" mem.pprof

vet:
	go vet ./...
