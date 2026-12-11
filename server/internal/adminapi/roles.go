package adminapi

// OperationRole is who may call an operation, as its x-role in api/admin.yaml says (SPEC §4.2).
type OperationRole string

const (
	OperationRoleNone    OperationRole = "none"    // no session needed: sign-in, session, /health
	OperationRoleManager OperationRole = "manager" // menu managers and admins
	OperationRoleAdmin   OperationRole = "admin"   // admins only
)
