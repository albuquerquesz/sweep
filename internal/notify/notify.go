// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package notify sends desktop notifications over the freedesktop D-Bus API
// (org.freedesktop.Notifications), falling back to notify-send. Waiting for
// an action is always bounded; on timeout the notification is closed so no
// stale popup is left in the notification center.
package notify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Urgency levels.
const (
	Low      byte = 0
	Normal   byte = 1
	Critical byte = 2
)

// Message is one notification.
type Message struct {
	Summary string
	Body    string
	Urgency byte
	Icon    string
	// Actions: key -> label, e.g. {"clean": "Clean now"}. Order is kept.
	Actions [][2]string
	// Wait bounds how long to wait for an action (0 = don't wait).
	Wait time.Duration
}

// Notifier sends notifications and returns the invoked action key, if any.
type Notifier interface {
	Send(ctx context.Context, m Message) (string, error)
}

// ErrNoDaemon means no notification daemon owns the bus name.
var ErrNoDaemon = errors.New("no notification daemon on the session bus")

const (
	busName = "org.freedesktop.Notifications"
	objPath = "/org/freedesktop/Notifications"
)

// EnsureBusEnv sets DBUS_SESSION_BUS_ADDRESS to the standard per-user socket
// when it is missing (e.g. a systemd unit started before the import).
func EnsureBusEnv() {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		return
	}
	sock := fmt.Sprintf("/run/user/%d/bus", os.Getuid())
	if _, err := os.Stat(sock); err == nil {
		os.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+sock)
	}
}

// Desktop tries D-Bus first and notify-send second.
type Desktop struct{}

// Send implements Notifier.
func (Desktop) Send(ctx context.Context, m Message) (string, error) {
	EnsureBusEnv()
	a, err := sendDBus(ctx, m)
	if err == nil || errors.Is(err, context.Canceled) {
		return a, err
	}
	if errors.Is(err, ErrNoDaemon) {
		return "", err
	}
	a, err2 := sendNotifySend(ctx, m)
	if err2 != nil {
		return "", fmt.Errorf("dbus: %v; notify-send: %w", err, err2)
	}
	return a, nil
}

// ServerInfo describes the running notification daemon.
type ServerInfo struct {
	Name, Vendor, Version string
	Capabilities          []string
}

// Probe reports the notification daemon, if any.
func Probe() (ServerInfo, error) {
	EnsureBusEnv()
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return ServerInfo{}, err
	}
	defer conn.Close()
	var has bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, busName).Store(&has); err != nil {
		return ServerInfo{}, err
	}
	if !has {
		return ServerInfo{}, ErrNoDaemon
	}
	obj := conn.Object(busName, objPath)
	var si ServerInfo
	var spec string
	if err := obj.Call(busName+".GetServerInformation", 0).Store(&si.Name, &si.Vendor, &si.Version, &spec); err != nil {
		return si, err
	}
	_ = obj.Call(busName+".GetCapabilities", 0).Store(&si.Capabilities)
	return si, nil
}

func sendDBus(ctx context.Context, m Message) (string, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var has bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, busName).Store(&has); err == nil && !has {
		return "", ErrNoDaemon
	}
	if m.Wait > 0 && len(m.Actions) > 0 {
		// Subscribe before Notify so a fast click is not missed.
		if err := conn.AddMatchSignal(dbus.WithMatchObjectPath(objPath), dbus.WithMatchInterface(busName)); err != nil {
			return "", err
		}
	}
	sigs := make(chan *dbus.Signal, 16)
	conn.Signal(sigs)
	obj := conn.Object(busName, objPath)
	var actions []string
	for _, a := range m.Actions {
		actions = append(actions, a[0], a[1])
	}
	icon := m.Icon
	if icon == "" {
		icon = "drive-harddisk"
	}
	hints := map[string]dbus.Variant{
		"urgency":                         dbus.MakeVariant(m.Urgency),
		"desktop-entry":                   dbus.MakeVariant("sweep"),
		"x-canonical-private-synchronous": dbus.MakeVariant("sweep"),
	}
	var id uint32
	if err := obj.Call(busName+".Notify", 0, "sweep", uint32(0), icon, m.Summary, m.Body, actions, hints, int32(-1)).Store(&id); err != nil {
		return "", err
	}
	if m.Wait <= 0 || len(m.Actions) == 0 {
		return "", nil
	}
	t := time.NewTimer(m.Wait)
	defer t.Stop()
	for {
		select {
		case s := <-sigs:
			if s == nil || len(s.Body) < 2 {
				continue
			}
			if sid, _ := s.Body[0].(uint32); sid != id {
				continue
			}
			switch s.Name {
			case busName + ".ActionInvoked":
				key, _ := s.Body[1].(string)
				obj.Call(busName+".CloseNotification", 0, id)
				return key, nil
			case busName + ".NotificationClosed":
				return "", nil
			}
		case <-t.C:
			obj.Call(busName+".CloseNotification", 0, id)
			return "", nil
		case <-ctx.Done():
			obj.Call(busName+".CloseNotification", 0, id)
			return "", ctx.Err()
		}
	}
}

func sendNotifySend(ctx context.Context, m Message) (string, error) {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return "", err
	}
	urg := map[byte]string{Low: "low", Normal: "normal", Critical: "critical"}[m.Urgency]
	icon := m.Icon
	if icon == "" {
		icon = "drive-harddisk"
	}
	args := []string{"-a", "sweep", "-u", urg, "-i", icon, "-h", "string:x-canonical-private-synchronous:sweep"}
	wait := m.Wait
	if len(m.Actions) > 0 && wait > 0 {
		// -A implies --wait; -t bounds it (notify-send >= 0.8 exits after -t ms).
		for _, a := range m.Actions {
			args = append(args, "-A", a[0]+"="+a[1])
		}
		args = append(args, "-t", fmt.Sprint(wait.Milliseconds()))
	} else {
		wait = 0
	}
	args = append(args, m.Summary, m.Body)
	cctx, cancel := context.WithTimeout(ctx, wait+15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, args...)
	out, err := cmd.Output()
	if err != nil && cctx.Err() == nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// NotifySendSupportsActions reports whether notify-send knows --action.
func NotifySendSupportsActions() (bool, error) {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "--help").CombinedOutput()
	return strings.Contains(string(out), "--action"), nil
}

// Recorder is a fake Notifier for tests and dry runs.
type Recorder struct {
	Sent   []Message
	Answer string
	Err    error // returned by Send when set
}

// Send records m and returns the configured answer.
func (r *Recorder) Send(_ context.Context, m Message) (string, error) {
	r.Sent = append(r.Sent, m)
	return r.Answer, r.Err
}
