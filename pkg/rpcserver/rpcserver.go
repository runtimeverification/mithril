package rpcserver

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/Overclock-Validator/mithril/pkg/accountsdb"
	"github.com/Overclock-Validator/mithril/pkg/sealevel"
	"github.com/filecoin-project/go-jsonrpc"
	bin "github.com/gagliardetto/binary"
)

type RpcServer struct {
	isReady       bool
	rpcService    *jsonrpc.RPCServer
	serv          *httptest.Server
	listener      net.Listener
	acctsDb       *accountsdb.AccountsDb
	epochSchedule *sealevel.SysvarEpochSchedule
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 7
// Risk Level: High
//
// Summary: Creates and configures RPC server with blockchain database integration
//
// Preconditions:
// - acctsDb must be properly initialized with blockchain data
// - port must be available and bindable
// - Epoch schedule sysvar must exist in accounts database
//
// Postconditions:
// - Returns configured RPC server ready for HTTP requests
// - JSON-RPC service registered with method handlers
// - Network listener established on specified port
// - Panics if critical initialization fails
//
// State Changes:
// - Allocates network listener and server structures
// - Reads epoch schedule from accounts database
// === END ANALYSIS ===
func NewRpcServer(acctsDb *accountsdb.AccountsDb, port uint16) *RpcServer {
	var err error
	rpcServer := &RpcServer{}

	addrStr := fmt.Sprintf("0.0.0.0:%d", port)
	rpcServer.listener, err = net.Listen("tcp", addrStr)
	if err != nil {
		panic(err)
	}

	rpcServer.rpcService = jsonrpc.NewServer(jsonrpc.WithServerMethodNameFormatter(
		func(namespace, method string) string {
			return strings.ToLower(string(method[0])) + method[1:]
		}))

	rpcServer.rpcService.Register("MithrilRpc", rpcServer)
	rpcServer.acctsDb = acctsDb
	rpcServer.epochSchedule = fetchAndUnmarshalEpochScheduleSysvar(acctsDb)

	return rpcServer
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 5
// Risk Level: High
//
// Summary: Fetches and deserializes epoch schedule sysvar from accounts database
//
// Preconditions:
// - acctsDb must contain epoch schedule sysvar at known address
// - Sysvar data must be in valid bincode format
//
// Postconditions:
// - Returns deserialized epoch schedule configuration
// - Panics if sysvar missing or malformed (critical system data)
//
// State Changes:
// - Reads from accounts database
// === END ANALYSIS ===
func fetchAndUnmarshalEpochScheduleSysvar(acctsDb *accountsdb.AccountsDb) *sealevel.SysvarEpochSchedule {
	epochScheduleAcct, err := acctsDb.GetAccount(0, sealevel.SysvarEpochScheduleAddr)
	if err != nil {
		panic("unable to get epochschedule when creating RPC server")
	}

	decoder := bin.NewBinDecoder(epochScheduleAcct.Data)
	var epochSchedule sealevel.SysvarEpochSchedule
	epochSchedule.MustUnmarshalWithDecoder(decoder)

	return &epochSchedule
}

// === METHOD ANALYSIS ===
// Complexity Score: 3
// Risk Level: Medium
//
// Summary: Starts RPC server in background goroutine to serve HTTP requests
//
// Preconditions:
// - RPC server must be properly initialized with listener and service
// - Network listener must be bound to port and ready to accept connections
//
// Postconditions:
// - HTTP server starts serving JSON-RPC requests asynchronously
// - Server continues running until listener is closed
// - Enables external access to blockchain data via RPC interface
//
// State Changes:
// - Starts background goroutine for HTTP server
// - Server begins accepting and processing network requests
// === END ANALYSIS ===
func (rpcServer *RpcServer) Start() {
	go http.Serve(rpcServer.listener, rpcServer.rpcService)
}
