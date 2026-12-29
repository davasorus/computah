# Dashboard browser assets

`dashboard.js` loads the browser application. The four feature files use
classic browser globals and must not use ES module exports. The server sends
each file from the same origin.

The Go dashboard bundle is a test asset. It joins the four feature files so
unit tests can run without a browser module loader.

Do not add inline script to the dashboard page. Add a same-origin file and
register the file in `dashboard_assets.go`.

## Test commands

Run the Go tests from the repository root:

```sh
go test ./internal/web
```

The browser tests use Node.js when it is available. The tests do not need an
external package.
