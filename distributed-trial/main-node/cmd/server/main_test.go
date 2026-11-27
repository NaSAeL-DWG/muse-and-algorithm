package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRunReportsOccupiedPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("TRIAL_ADDR", listener.Addr().String())
	t.Setenv("TRIAL_DATA_DIR", t.TempDir())
	t.Setenv("TRIAL_WORKER_URL", "http://127.0.0.1:8092")
	t.Setenv("TRIAL_ADMIN_TOKEN", "test-admin-abcdefghijklmnopqrstuvwxyz")
	t.Setenv("TRIAL_NODE_TOKEN", "test-node-abcdefghijklmnopqrstuvwxyz")
	t.Setenv("TRIAL_PRECHECK_ENABLED", "false")
	t.Setenv("TRIAL_MASTER_KEY", "")
	if err := run(); err == nil {
		t.Fatal("端口被占用时应返回启动失败")
	}
	// 子进程执行同一入口，验证主函数确实把启动失败转换为非零退出码。
	command := exec.Command(os.Args[0], "-test.run=^TestMainFailureProcess$")
	command.Env = append(os.Environ(), "TRIAL_TEST_MAIN_FAILURE=true")
	output, err := command.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(string(output), "监听失败") {
		t.Fatalf("启动失败进程应以1退出：%s，错误=%v", output, err)
	}
}

func TestMainFailureProcess(t *testing.T) {
	if os.Getenv("TRIAL_TEST_MAIN_FAILURE") == "true" {
		main()
	}
}
