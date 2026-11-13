package main

import (
	"strings"
	"testing"
)

func TestEC2ControllerRequiresPinnedProfileAndSeparateLauncherCredentials(t *testing.T) {
	set := func(env map[string]string) {
		for key, value := range env {
			t.Setenv(key, value)
		}
	}
	set(map[string]string{
		"SEMA_WORKER_EC2_REGION": "us-east-1", "SEMA_WORKER_EC2_ACCOUNT": "012345678901", "SEMA_WORKER_EC2_AMI": "ami-0abc",
		"SEMA_WORKER_EC2_TYPE": "t3.small", "SEMA_WORKER_EC2_SUBNET": "subnet-private", "SEMA_WORKER_EC2_VPC": "vpc-1",
		"SEMA_WORKER_EC2_INSTANCE_PROFILE": "arn:aws:iam::012345678901:instance-profile/worker", "SEMA_WORKER_EC2_SECURITY_GROUP": "sg-worker",
		"SEMA_EC2_CONTROL_URL": "https://api.example.test", "SEMA_EC2_AGENT_PATH": "/opt/semaphore/sema-app",
		"SEMA_EC2_AGENT_SHA256": strings.Repeat("a", 64), "SEMA_EC2_APP_PORT": "18080", "SEMA_EC2_INGRESS_PORT": "18443",
		"SEMA_WORKER_EC2_ACCESS_KEY": "AKIDOBSERVER", "SEMA_WORKER_EC2_SECRET_KEY": "observer-secret",
	})
	if _, err := ec2Launcher(); err == nil {
		t.Fatal("controller started without launcher credentials")
	}
	set(map[string]string{"SEMA_EC2_LAUNCHER_ACCESS_KEY": "AKIDOBSERVER", "SEMA_EC2_LAUNCHER_SECRET_KEY": "launcher-secret"})
	if _, err := ec2Launcher(); err == nil {
		t.Fatal("controller reused the observer credentials to launch")
	}
	set(map[string]string{"SEMA_EC2_LAUNCHER_ACCESS_KEY": "AKIDLAUNCHER"})
	if _, err := ec2Launcher(); err != nil {
		t.Fatalf("valid controller profile refused: %v", err)
	}
	for key, value := range map[string]string{
		"SEMA_EC2_CONTROL_URL": "http://api.example.test", "SEMA_EC2_AGENT_SHA256": "unpinned",
		"SEMA_WORKER_EC2_SECURITY_GROUP": "", "SEMA_EC2_INGRESS_PORT": "18080",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if _, err := ec2Launcher(); err == nil {
				t.Fatalf("controller accepted %s=%q", key, value)
			}
		})
	}
	t.Run("instance role", func(t *testing.T) {
		t.Setenv("SEMA_EC2_LAUNCHER_ACCESS_KEY", "")
		t.Setenv("SEMA_EC2_LAUNCHER_SECRET_KEY", "")
		t.Setenv("SEMA_EC2_LAUNCHER_CREDENTIALS", "instance-role")
		if _, err := ec2Launcher(); err != nil {
			t.Fatalf("instance-role launcher refused: %v", err)
		}
		t.Setenv("SEMA_EC2_LAUNCHER_CREDENTIALS", "anything-else")
		if _, err := ec2Launcher(); err == nil {
			t.Fatal("an unknown credential source was accepted")
		}
	})
}
