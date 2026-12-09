# Tineti minte sa dati git pull si git push!!!

**Nu folositi un folder src!!!**
Puneti fisierele in directorul root.
Folosim go 1.27.3. Instalam folosind https://mise.jdx.dev/.

# Typical Day-to-Day Loop

1. Write code and add external `import` statements in your `.go` files.
2. Run **`go mod tidy`** to fetch the packages.
3. Run **`go fmt ./... && go vet ./...`** to format code and catch static errors.
4. Run **`go test -race ./...`** to verify tests pass, then **`go build`** to produce your binary.

Use `go run` during active development to execute code immediately, and `go build` when you want a standalone executable binary. Run all commands from the root directory where your `go.mod` file lives.

---
# How to compile/run
### 1. Run Immediately During Development (`go run`)

`go run` compiles your code into a temporary directory, executes it, and deletes the temporary binary when the program exits.

* **If `main.go` is in the root folder:**
```bash
go run .

```


Use `.` instead of `main.go` so Go compiles every `.go` file in `package main` together rather than just a single file.
* **If `main.go` is inside a `cmd/` subfolder:**
```bash
go run ./cmd/api

```


* **Passing flags or arguments to your app:** Place them after the package path:
```bash
go run . --port=8080

```



---

### 2. Compile into an Executable Binary (`go build`)

`go build` compiles your code and all dependencies into a single native binary that runs without Go installed on the target machine.

1. **Compile the binary** into a `bin/` folder so executables do not clutter your root directory:
```bash
# Single-root layout
go build -o bin/app .

# Multi-binary cmd/ layout
go build -o bin/api ./cmd/api

```


*(On Windows, include the `.exe` extension: `go build -o bin\app.exe .`)*
2. **Execute the compiled binary:**
```bash
# macOS / Linux
./bin/app
