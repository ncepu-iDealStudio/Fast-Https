package cli

import (
	"net"
	"os"
	"testing"

	"fast-https/management/svcctl"
	"fast-https/management/txn"
)

func TestFromTxnErrorDistinguishesPortPermissionFromInUse(t *testing.T) {
	permPortErr := &svcctl.PortError{
		Port: 80,
		Err:  &net.OpError{Op: "listen", Net: "tcp", Err: os.ErrPermission},
	}
	cePerm := FromTxnError("site.add", permPortErr)
	if cePerm.Code != CodePermissionDenied || ExitCode(cePerm) != 3 {
		t.Fatalf("direct permission PortError: code=%s exit=%d, want %s / 3", cePerm.Code, ExitCode(cePerm), CodePermissionDenied)
	}
	if len(cePerm.Details) != 1 || cePerm.Details[0].Code != txn.CodePermission {
		t.Fatalf("direct permission PortError details = %+v", cePerm.Details)
	}

	wrappedPerm := &txn.Error{
		Code:    txn.CodePermission,
		Message: permPortErr.Error(),
		Err:     permPortErr,
	}
	ceTxnPerm := FromTxnError("cache.add", wrappedPerm)
	if ceTxnPerm.Code != CodePermissionDenied || ExitCode(ceTxnPerm) != 3 {
		t.Fatalf("txn permission PortError: code=%s exit=%d, want %s / 3", ceTxnPerm.Code, ExitCode(ceTxnPerm), CodePermissionDenied)
	}
	if len(ceTxnPerm.Details) != 1 || ceTxnPerm.Details[0].Code != txn.CodePermission {
		t.Fatalf("txn permission PortError details = %+v", ceTxnPerm.Details)
	}

	inUseErr := &svcctl.PortError{Port: 18080}
	ceInUse := FromTxnError("site.add", inUseErr)
	if ceInUse.Code != CodeConflict || ExitCode(ceInUse) != 10 {
		t.Fatalf("in-use PortError: code=%s exit=%d, want %s / 10", ceInUse.Code, ExitCode(ceInUse), CodeConflict)
	}
	if len(ceInUse.Details) != 1 || ceInUse.Details[0].Code != txn.CodePortInUse {
		t.Fatalf("in-use PortError details = %+v", ceInUse.Details)
	}
}
