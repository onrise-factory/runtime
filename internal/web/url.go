package web

// TokenQueryParam is the query-parameter name BuildUIURL attaches the
// token under, and the name AuthMiddleware checks when a credential
// arrives as a query parameter rather than an Authorization header.
// Named by this task; documented here and in the pull request, since
// nothing in the existing codebase names a convention to anchor on.
const TokenQueryParam = "token"
