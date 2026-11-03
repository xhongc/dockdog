package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type containerDetails struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Image         string            `json:"image"`
	Created       string            `json:"created"`
	Status        string            `json:"status"`
	RestartCount  int               `json:"restartCount"`
	RestartPolicy string            `json:"restartPolicy"`
	Environment   []string          `json:"environment"`
	Mounts        []map[string]any  `json:"mounts"`
	Networks      map[string]any    `json:"networks"`
	Labels        map[string]string `json:"labels"`
}

type imageDetails struct {
	ID           string            `json:"id"`
	RepoTags     []string          `json:"repoTags"`
	RepoDigests  []string          `json:"repoDigests"`
	Size         int64             `json:"size"`
	Created      string            `json:"created"`
	OS           string            `json:"os"`
	Architecture string            `json:"architecture"`
	Labels       map[string]string `json:"labels"`
}

type volumeDetails struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Mountpoint string            `json:"mountpoint"`
	CreatedAt  string            `json:"createdAt"`
	Scope      string            `json:"scope"`
	Labels     map[string]string `json:"labels"`
	Containers []container       `json:"containers"`
}

type networkDetails struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Scope      string            `json:"scope"`
	Internal   bool              `json:"internal"`
	Attachable bool              `json:"attachable"`
	Subnet     []string          `json:"subnet"`
	Labels     map[string]string `json:"labels"`
	Containers []string          `json:"containers"`
}

var imageReferencePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]{0,255}$`)

func inspectContainer(id string) (containerDetails, error) {
	if !validResourceID(id) {
		return containerDetails{}, fmt.Errorf("容器标识无效")
	}
	out, err := docker("container", "inspect", id)
	if err != nil {
		return containerDetails{}, err
	}
	var raw []struct {
		ID           string `json:"Id"`
		Name         string `json:"Name"`
		Created      string `json:"Created"`
		RestartCount int    `json:"RestartCount"`
		Config       struct {
			Image  string            `json:"Image"`
			Env    []string          `json:"Env"`
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		State struct {
			Status string `json:"Status"`
		} `json:"State"`
		HostConfig struct {
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
		} `json:"HostConfig"`
		Mounts          []map[string]any `json:"Mounts"`
		NetworkSettings struct {
			Networks map[string]any `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || len(raw) != 1 {
		return containerDetails{}, fmt.Errorf("解析容器详情失败")
	}
	item := raw[0]
	for i, value := range item.Config.Env {
		key, _, _ := strings.Cut(value, "=")
		if sensitiveKey(key) {
			item.Config.Env[i] = key + "=[已隐藏]"
		}
	}
	return containerDetails{
		ID: item.ID, Name: strings.TrimPrefix(item.Name, "/"), Image: item.Config.Image,
		Created: item.Created, Status: item.State.Status, RestartCount: item.RestartCount,
		RestartPolicy: item.HostConfig.RestartPolicy.Name, Environment: item.Config.Env,
		Mounts: item.Mounts, Networks: item.NetworkSettings.Networks, Labels: item.Config.Labels,
	}, nil
}

func sensitiveKey(key string) bool {
	key = strings.ToUpper(key)
	return strings.Contains(key, "PASSWORD") || strings.Contains(key, "SECRET") || strings.Contains(key, "TOKEN") || strings.Contains(key, "API_KEY") || strings.Contains(key, "PRIVATE_KEY")
}

func inspectImage(reference string) (imageDetails, error) {
	if !imageReferencePattern.MatchString(reference) || strings.HasPrefix(reference, "-") {
		return imageDetails{}, fmt.Errorf("镜像标识无效")
	}
	out, err := docker("image", "inspect", reference)
	if err != nil {
		return imageDetails{}, err
	}
	var raw []struct {
		ID           string   `json:"Id"`
		RepoTags     []string `json:"RepoTags"`
		RepoDigests  []string `json:"RepoDigests"`
		Size         int64    `json:"Size"`
		Created      string   `json:"Created"`
		OS           string   `json:"Os"`
		Architecture string   `json:"Architecture"`
		Config       struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || len(raw) != 1 {
		return imageDetails{}, fmt.Errorf("解析镜像详情失败")
	}
	item := raw[0]
	return imageDetails{item.ID, item.RepoTags, item.RepoDigests, item.Size, item.Created, item.OS, item.Architecture, item.Config.Labels}, nil
}

func inspectVolume(name string) (volumeDetails, error) {
	if !volumeNamePattern.MatchString(name) {
		return volumeDetails{}, fmt.Errorf("数据卷名称无效")
	}
	out, err := docker("volume", "inspect", name)
	if err != nil {
		return volumeDetails{}, err
	}
	var raw []struct {
		Name       string            `json:"Name"`
		Driver     string            `json:"Driver"`
		Mountpoint string            `json:"Mountpoint"`
		CreatedAt  string            `json:"CreatedAt"`
		Scope      string            `json:"Scope"`
		Labels     map[string]string `json:"Labels"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || len(raw) != 1 {
		return volumeDetails{}, fmt.Errorf("解析数据卷详情失败")
	}
	usedBy, err := docker("ps", "-a", "--filter", "volume="+name, "--format", "{{.ID}}\t{{.Names}}\t{{.Image}}\t{{.State}}\t{{.Status}}\t{{.Ports}}")
	if err != nil {
		return volumeDetails{}, err
	}
	containers := []container{}
	for _, line := range strings.Split(strings.TrimSpace(string(usedBy)), "\n") {
		fields := strings.Split(line, "\t")
		if line == "" || len(fields) != 6 {
			continue
		}
		containers = append(containers, container{ID: fields[0], Name: fields[1], Image: fields[2], State: fields[3], Status: fields[4], Ports: fields[5]})
	}
	item := raw[0]
	return volumeDetails{item.Name, item.Driver, item.Mountpoint, item.CreatedAt, item.Scope, item.Labels, containers}, nil
}

func inspectNetwork(id string) (networkDetails, error) {
	if !validResourceID(id) {
		return networkDetails{}, fmt.Errorf("网络标识无效")
	}
	out, err := docker("network", "inspect", id)
	if err != nil {
		return networkDetails{}, err
	}
	var raw []struct {
		ID         string `json:"Id"`
		Name       string `json:"Name"`
		Driver     string `json:"Driver"`
		Scope      string `json:"Scope"`
		Internal   bool   `json:"Internal"`
		Attachable bool   `json:"Attachable"`
		IPAM       struct {
			Config []struct {
				Subnet string `json:"Subnet"`
			} `json:"Config"`
		} `json:"IPAM"`
		Labels     map[string]string `json:"Labels"`
		Containers map[string]struct {
			Name string `json:"Name"`
		} `json:"Containers"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || len(raw) != 1 {
		return networkDetails{}, fmt.Errorf("解析网络详情失败")
	}
	item := raw[0]
	subnets := make([]string, 0, len(item.IPAM.Config))
	for _, config := range item.IPAM.Config {
		subnets = append(subnets, config.Subnet)
	}
	containers := make([]string, 0, len(item.Containers))
	for _, current := range item.Containers {
		containers = append(containers, current.Name)
	}
	slices.Sort(containers)
	return networkDetails{item.ID, item.Name, item.Driver, item.Scope, item.Internal, item.Attachable, subnets, item.Labels, containers}, nil
}

func createVolume(name string) error {
	if !volumeNamePattern.MatchString(name) {
		return fmt.Errorf("数据卷名称无效")
	}
	_, err := docker("volume", "create", name)
	return err
}

func createNetwork(name, driver string) error {
	if !volumeNamePattern.MatchString(name) || (driver != "bridge" && driver != "overlay" && driver != "macvlan" && driver != "ipvlan") {
		return fmt.Errorf("网络名称或驱动无效")
	}
	_, err := docker("network", "create", "--driver", driver, name)
	return err
}

func deleteImages(ids []string) []string {
	failed := make([]string, 0)
	seen := make(map[string]bool)
	for _, id := range ids {
		if !validResourceID(id) || seen[id] {
			failed = append(failed, id+": 镜像标识无效")
			continue
		}
		seen[id] = true
		if _, err := docker("image", "rm", id); err != nil {
			failed = append(failed, id+": "+err.Error())
		}
	}
	return failed
}

func pruneDanglingImages() (string, error) {
	out, err := docker("image", "prune", "--force")
	return strings.TrimSpace(string(out)), err
}
