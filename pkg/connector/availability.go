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
	"github.com/SENERGY-Platform/mgw-zigbee-dc/pkg/model"
)

// The availability zigbee2mqtt publishes is kept apart from the state sent to the device-manager. Senders
// only record it and wake the device handling, which compares it with the sent state and sends the device
// again if they differ. The device handling therefore stays the only one to send devices, and a sender
// never waits for it.

func (this *Connector) getAvailability(ieeeAddress string) model.ZigbeeAvailability {
	this.stateMux.Lock()
	defer this.stateMux.Unlock()
	return this.availability[ieeeAddress]
}

// setAvailability records the availability and wakes the device handling if it changed
func (this *Connector) setAvailability(ieeeAddress string, availability model.ZigbeeAvailability) {
	this.stateMux.Lock()
	defer this.stateMux.Unlock()
	this.setAvailabilityLocked(ieeeAddress, availability)
}

// markReachable sets a device online that zigbee2mqtt reported offline and that sent a message since;
// zigbee2mqtt publishes online itself, but the order of both messages is not kept on the way here
func (this *Connector) markReachable(ieeeAddress string) {
	this.stateMux.Lock()
	defer this.stateMux.Unlock()
	if this.availability[ieeeAddress] == model.ZigbeeAvailabilityOffline {
		this.setAvailabilityLocked(ieeeAddress, model.ZigbeeAvailabilityOnline)
	}
}

func (this *Connector) setAvailabilityLocked(ieeeAddress string, availability model.ZigbeeAvailability) {
	if this.availability[ieeeAddress] == availability {
		return
	}
	if availability == model.ZigbeeAvailabilityUnknown {
		delete(this.availability, ieeeAddress)
	} else {
		this.availability[ieeeAddress] = availability
	}
	this.availabilityChanged[ieeeAddress] = true
	select {
	case this.availabilitySignal <- struct{}{}:
	default:
		// a wake-up is pending already; it takes every change recorded until then
	}
}

func (this *Connector) takeAvailabilityChanges() (ieeeAddresses []string) {
	this.stateMux.Lock()
	defer this.stateMux.Unlock()
	for ieeeAddress := range this.availabilityChanged {
		ieeeAddresses = append(ieeeAddresses, ieeeAddress)
	}
	clear(this.availabilityChanged)
	return ieeeAddresses
}

// applyAvailabilityChanges sends every registered device again whose state changed with its availability;
// a device not registered yet gets its state from the availability once it is
func (this *Connector) applyAvailabilityChanges() {
	for _, ieeeAddress := range this.takeAvailabilityChanges() {
		registered, ok := this.getRegisteredDevice(ieeeAddress)
		if !ok {
			continue
		}
		state := this.getDeviceState(registered.device)
		if state == registered.info.State {
			continue
		}
		this.config.GetLogger().Info("device state changed by availability", "deviceIeeeAddress", ieeeAddress, "state", state)
		info := registered.info
		info.State = state
		this.storeRegisteredDevice(registered.device, info)
		err := this.mgw.SetDevice(this.getDeviceId(registered.device), info)
		if err != nil {
			this.config.GetLogger().Error("unable to set device", "deviceIeeeAddress", ieeeAddress, "error", err)
		}
	}
}
