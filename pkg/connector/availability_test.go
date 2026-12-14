/*
 * Copyright (c) 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package connector

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/SENERGY-Platform/mgw-zigbee-dc/pkg/configuration"
	"github.com/SENERGY-Platform/mgw-zigbee-dc/pkg/mgw"
	"github.com/SENERGY-Platform/mgw-zigbee-dc/pkg/model"
)

// stateHistoryMgw records every state sent to the device-manager, in order
type stateHistoryMgw struct {
	MgwClient
	mux    sync.Mutex
	states []mgw.State
	infos  []mgw.DeviceInfo
}

func (this *stateHistoryMgw) SetDevice(_ string, info mgw.DeviceInfo) error {
	this.mux.Lock()
	defer this.mux.Unlock()
	this.states = append(this.states, info.State)
	this.infos = append(this.infos, info)
	return nil
}

func (this *stateHistoryMgw) sent() []mgw.State {
	this.mux.Lock()
	defer this.mux.Unlock()
	return slices.Clone(this.states)
}

func (this *stateHistoryMgw) last() mgw.DeviceInfo {
	this.mux.Lock()
	defer this.mux.Unlock()
	if len(this.infos) == 0 {
		return mgw.DeviceInfo{}
	}
	return this.infos[len(this.infos)-1]
}

func TestAvailability(t *testing.T) {
	lamp := model.ZigbeeDeviceInfo{IeeeAddress: "0x01", FriendlyName: "lamp", Supported: true, InterviewCompleted: true,
		Definition: model.ZigbeeDeviceInfoDefinition{Vendor: "vendor", Model: "m1", Exposes: testExposes}}
	start := func(t *testing.T) (*Connector, *stateHistoryMgw) {
		ctx, cancel := context.WithCancel(context.Background())
		wg := &sync.WaitGroup{}
		t.Cleanup(func() { cancel(); wg.Wait() })
		mgwClient := &stateHistoryMgw{}
		c := &Connector{
			config:              configuration.Config{DeviceIdPrefix: "zigbee:"},
			deviceupdatebuffer:  make(chan []model.ZigbeeDeviceInfo, 10),
			devicerepo:          &retryRepo{},
			registered:          map[string]registeredDevice{},
			availability:        map[string]model.ZigbeeAvailability{},
			availabilityChanged: map[string]bool{},
			availabilitySignal:  make(chan struct{}, 1),
			mgw:                 mgwClient,
			zigbee:              &retryZigbee{},
		}
		err := c.startDeviceHandling(ctx, wg)
		if err != nil {
			t.Fatal(err)
		}
		return c, mgwClient
	}
	// register sends the device list and waits until the device is sent once more
	register := func(t *testing.T, c *Connector, mgwClient *stateHistoryMgw, device model.ZigbeeDeviceInfo) {
		t.Helper()
		before := len(mgwClient.sent())
		c.DeviceInfoUpdate([]model.ZigbeeDeviceInfo{device})
		waitFor(t, func() bool { return len(mgwClient.sent()) > before })
	}
	waitForStates := func(t *testing.T, mgwClient *stateHistoryMgw, want ...mgw.State) {
		t.Helper()
		waitFor(t, func() bool { return len(mgwClient.sent()) >= len(want) })
		if sent := mgwClient.sent(); !slices.Equal(sent, want) {
			t.Fatalf("sent states %v, want %v", sent, want)
		}
	}

	t.Run("a device zigbee2mqtt reports offline is sent offline and online again", func(t *testing.T) {
		c, mgwClient := start(t)
		register(t, c, mgwClient, lamp)
		c.Availability(lamp, model.ZigbeeAvailabilityOffline)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline)
		c.Availability(lamp, model.ZigbeeAvailabilityOnline)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline, mgw.Online)
		if info := mgwClient.last(); info.Name != "lamp" || info.DeviceType != "dt-m1" {
			t.Errorf("availability change sent without name or device type: %#v", info)
		}
	})

	t.Run("the device list keeps a device offline that zigbee2mqtt reports offline", func(t *testing.T) {
		c, mgwClient := start(t)
		register(t, c, mgwClient, lamp)
		c.Availability(lamp, model.ZigbeeAvailabilityOffline)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline)
		register(t, c, mgwClient, lamp)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline, mgw.Offline)
	})

	t.Run("an availability received before the registration decides the first state", func(t *testing.T) {
		c, mgwClient := start(t)
		c.Availability(lamp, model.ZigbeeAvailabilityOffline)
		register(t, c, mgwClient, lamp)
		waitForStates(t, mgwClient, mgw.Offline)
	})

	t.Run("a message of a device reported offline sets it online and its events pass", func(t *testing.T) {
		c, mgwClient := start(t)
		register(t, c, mgwClient, lamp)
		c.Availability(lamp, model.ZigbeeAvailabilityOffline)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline)
		if !c.eventIsAllowed(EventDesc{Device: lamp}) {
			t.Error("event of a registered device reported offline is dropped")
		}
		c.StateObserved(lamp.IeeeAddress, []byte(`{"state":"ON"}`))
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline, mgw.Online)
	})

	t.Run("a message of a device without availability changes nothing", func(t *testing.T) {
		c, mgwClient := start(t)
		register(t, c, mgwClient, lamp)
		c.StateObserved(lamp.IeeeAddress, []byte(`{"state":"ON"}`))
		c.Availability(lamp, model.ZigbeeAvailabilityOnline)
		// the next state sent comes from the device list, nothing was sent in between
		register(t, c, mgwClient, lamp)
		waitForStates(t, mgwClient, mgw.Online, mgw.Online)
	})

	t.Run("a removed availability sets a device online", func(t *testing.T) {
		c, mgwClient := start(t)
		register(t, c, mgwClient, lamp)
		c.Availability(lamp, model.ZigbeeAvailabilityOffline)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline)
		c.Availability(lamp, model.ZigbeeAvailabilityUnknown)
		waitForStates(t, mgwClient, mgw.Online, mgw.Offline, mgw.Online)
	})

	t.Run("a disabled device stays offline when zigbee2mqtt reports it online", func(t *testing.T) {
		c, mgwClient := start(t)
		disabled := lamp
		disabled.Disabled = true
		c.Availability(disabled, model.ZigbeeAvailabilityOffline)
		register(t, c, mgwClient, disabled)
		c.Availability(disabled, model.ZigbeeAvailabilityOnline)
		// the next state sent comes from the device list, nothing was sent in between
		register(t, c, mgwClient, disabled)
		waitForStates(t, mgwClient, mgw.Offline, mgw.Offline)
	})

	t.Run("an unregistered device stays without events whatever its availability", func(t *testing.T) {
		c, _ := start(t)
		c.Availability(lamp, model.ZigbeeAvailabilityOnline)
		c.StateObserved(lamp.IeeeAddress, []byte(`{"state":"ON"}`))
		if c.eventIsAllowed(EventDesc{Device: lamp}) {
			t.Error("event of an unregistered device passes")
		}
	})
}
