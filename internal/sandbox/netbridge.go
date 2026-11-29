package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// NetnsBridgeSubcommand is the internal hidden subcommand used inside bwrap --unshare-net
// to bring up loopback and forward 127.0.0.1:<port> to the host egress Unix socket.
const NetnsBridgeSubcommand = "__netns-bridge"

var registeredBridgeBin string

// RegisterSelfAsBridgeBin marks the current executable as supporting NetnsBridgeSubcommand.
func RegisterSelfAsBridgeBin() {
	if exe, err := os.Executable(); err == nil && exe != "" {
		registeredBridgeBin = CanonicalPath(exe)
	}
}

// RunNetnsBridge executes inside an isolated network namespace:
//  1. brings up loopback interface "lo" (Linux);
//  2. listens on 127.0.0.1:0 and forwards connections to unixSock;
//  3. sets HTTP_PROXY / HTTPS_PROXY and executes the target command argv.
func RunNetnsBridge(args []string) int {
	var unixSock string
	var target []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--unix":
			if i+1 < len(args) {
				unixSock = args[i+1]
				i++
			}
		case "--":
			target = args[i+1:]
			i = len(args)
		}
	}
	if unixSock == "" || len(target) == 0 {
		fmt.Fprintln(os.Stderr, "keel-sandbox __netns-bridge: missing --unix <sock> -- <argv...>")
		return 125
	}
	if err := bringUpLoopback(); err != nil {
		fmt.Fprintf(os.Stderr, "keel-sandbox __netns-bridge: loopback up failed: %v\n", err)
		return 125
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "keel-sandbox __netns-bridge: listen failed: %v\n", err)
		return 125
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go bridgeToUnix(c, unixSock)
		}
	}()

	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		fmt.Fprintln(os.Stderr, "keel-sandbox __netns-bridge: invalid tcp listener")
		return 125
	}
	proxyURL := fmt.Sprintf("http://127.0.0.1:%d", tcpAddr.Port)
	env := WithProxyEnv(os.Environ(), proxyURL)

	cmd := exec.Command(target[0], target[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "keel-sandbox __netns-bridge: start failed: %v\n", err)
		return 126
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for sig := range sigCh {
			if cmd.Process != nil {
				_ = cmd.Process.Signal(sig)
			}
		}
	}()

	err = cmd.Wait()
	signal.Stop(sigCh)
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}

func bridgeToUnix(client net.Conn, unixSock string) {
	up, err := net.Dial("unix", unixSock)
	if err != nil {
		_ = client.Close()
		return
	}
	go pipeHalfClose(up, client)
	pipeHalfClose(client, up)
}
