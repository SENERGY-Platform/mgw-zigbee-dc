/*
 * Copyright (c) 2023 InfAI (CC SES)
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

package zigbee2mqtt

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/SENERGY-Platform/mgw-zigbee-dc/pkg/model"
	paho "github.com/eclipse/paho.mqtt.golang"
)

func (this *Client) startEventListener() error {
	token := this.mqtt.Subscribe(this.getEventTopic(), byte(this.config.ZigbeeQos), this.eventHandler)
	token.Wait()
	return token.Error()
}

func (this *Client) getEventTopic() string {
	return this.config.ZigbeeMqttTopicPrefix + "#"
}

func (this *Client) eventHandler(client paho.Client, message paho.Message) {
	topic := message.Topic()
	if strings.HasPrefix(topic, this.config.ZigbeeMqttTopicPrefix+"bridge/") {
		return
	}
	deviceName := strings.TrimPrefix(topic, this.config.ZigbeeMqttTopicPrefix)
	if name, ok := strings.CutSuffix(deviceName, availabilityTopicSuffix); ok {
		this.availabilityHandler(name, message.Payload())
		return
	}
	device, err := this.register.GetByFriendlyName(nil, deviceName)
	if errors.Is(err, model.ErrNotFound) {
		return
	}
	if err != nil {
		this.config.GetLogger().Error("unable to get friendly device name", "deviceName", deviceName, "error", err)
		return
	}
	if !message.Retained() {
		// outside of valueMux; the connector only matches and hands answers to their own goroutines
		this.connector.StateObserved(device.IeeeAddress, message.Payload())
	}
	this.valueMux.Lock()
	defer this.valueMux.Unlock()
	this.values[device.IeeeAddress] = message.Payload()
	this.connector.Event(device, message.Payload())
}

const availabilityTopicSuffix = "/availability"

// availabilityHandler passes the availability of a known device on; groups have an availability topic too,
// but are not in the register
func (this *Client) availabilityHandler(deviceName string, payload []byte) {
	device, err := this.register.GetByFriendlyName(nil, deviceName)
	if errors.Is(err, model.ErrNotFound) {
		return
	}
	if err != nil {
		this.config.GetLogger().Error("unable to get friendly device name", "deviceName", deviceName, "error", err)
		return
	}
	availability, err := parseAvailability(payload)
	if err != nil {
		this.config.GetLogger().Warn("ignore availability message", "deviceIeeeAddress", device.IeeeAddress, "error", err)
		return
	}
	this.connector.Availability(device, availability)
}

// parseAvailability reads {"state":"online"} as zigbee2mqtt publishes it since 2.0, and the plain text
// "online" of older versions with legacy_availability_payload; an empty payload removes a retained message
func parseAvailability(payload []byte) (model.ZigbeeAvailability, error) {
	state := strings.TrimSpace(string(payload))
	if state == "" {
		return model.ZigbeeAvailabilityUnknown, nil
	}
	msg := struct {
		State string `json:"state"`
	}{}
	if json.Unmarshal(payload, &msg) == nil {
		state = msg.State
	}
	switch availability := model.ZigbeeAvailability(state); availability {
	case model.ZigbeeAvailabilityOnline, model.ZigbeeAvailabilityOffline:
		return availability, nil
	default:
		return model.ZigbeeAvailabilityUnknown, fmt.Errorf("unexpected availability payload %q", payload)
	}
}

func (this *Client) RefreshEventValues() error {
	devices, err := this.register.List(nil)
	if err != nil {
		return err
	}
	for _, device := range devices {
		if !device.Disabled && device.Supported && device.InterviewCompleted {
			err = this.RefreshDeviceEventValues(device)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (this *Client) RefreshDeviceEventValues(device model.ZigbeeDeviceInfo) error {
	pl, err := json.Marshal(getZigbeeGetMessage(device))
	if err != nil {
		return err
	}
	return this.send(this.config.ZigbeeMqttTopicPrefix+device.FriendlyName+"/get", 2, false, pl)
}

func getZigbeeGetMessage(device model.ZigbeeDeviceInfo) (req map[string]interface{}) {
	req = map[string]interface{}{}
	todo := []model.ZigbeeDeviceInfoFeature{}
	todo = append(todo, device.Definition.Exposes...)
	for i := 0; i < len(todo); i++ {
		field := todo[i]
		if field.Property != "" {
			if field.Access == 0 || checkZigbeeAccess(field.Access, ZigbeeGetAccess) {
				req[field.Property] = nil
			}
		} else if len(field.Features) > 0 {
			todo = append(todo, field.Features...)
		}
	}
	return
}
