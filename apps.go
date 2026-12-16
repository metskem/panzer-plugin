package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"code.cloudfoundry.org/cli/v8/cf/terminal"
	"code.cloudfoundry.org/cli/v8/plugin"
	"github.com/cloudfoundry/go-cfclient/v3/client"
	"github.com/cloudfoundry/go-cfclient/v3/resource"
	"github.com/integrii/flaggy"
	"github.com/rabobank/panzer-plugin/conf"
)

var (
	appData             = make(map[string]*resource.App)
	processes           = make([]*resource.Process, 0)
	processStats        = make(map[string]*resource.ProcessStats)
	dropletData         = make(map[string]*resource.Droplet)
	processMutex        sync.Mutex
	concurrencyCounter  int32
	concurrencyCounterP *int32
	totalApps           = 0
	totalAppsStarted    = 0
	totalInstances      = 0
	totalMemory         = 0
	totalDisk           = 0
	totalLog            = 0
	totalMemoryUsed     = 0
	totalDiskUsed       = 0
	totalLogUsed        = 0
	totalCpuUsed        float64
)

type ProcessList []*resource.Process

func (list ProcessList) Len() int {
	return len(list)
}

func (list ProcessList) Less(i, j int) bool {
	return strings.ToLower(appData[list[i].Relationships.App.Data.GUID].Name) < strings.ToLower(appData[list[j].Relationships.App.Data.GUID].Name)
}

func (list ProcessList) Swap(i, j int) {
	list[i], list[j] = list[j], list[i]
}

const (
	colAppName                      = "Name"
	colState                        = "State"
	colMemory                       = "Memory"
	colLogRate                      = "LogRate"
	colDisk                         = "Disk"
	colType                         = "Type"
	colInstances                    = "#Inst"
	colIx                           = "Ix"
	colHost                         = "Host"
	colCpu                          = "Cpu%"
	colMemUsed                      = "MemUsed"
	colDiskUsed                     = "DiskUsed"
	colLogRateUsed                  = "LogRateUsed"
	colCreated                      = "Created"
	colUpdated                      = "Updated"
	colBuildpacks                   = "Buildpacks"
	colBuildpacksVersion            = "BuildpacksVersion"
	colStackApp                     = "StackApp"
	colStackDroplet                 = "StackDroplet"
	colDropletLastUpdated           = "DropletLastUpdated"
	colHealthCheck                  = "HealthCheck"
	colHealthCheckInvocationTimeout = "InvocTmout"
	colHealthCheckTimeout           = "Tmout"
	colGuid                         = "Guid"
	colProcState                    = "ProcState"
	colProcType                     = "ProcType"
	colUptime                       = "Uptime"
	colInstancePorts                = "InstancePorts"
	colIsoSeg                       = "IsoSeg"
	colLabels                       = "Labels"
)

var DefaultColumns = []string{colAppName, colState, colMemory, colDisk, colUpdated, colHealthCheck, colInstances, colHost, colProcState, colUptime, colCpu, colMemUsed}
var ValidColumns = []string{colAppName, colState, colMemory, colLogRate, colDisk, colType, colInstances, colHost, colCpu, colMemUsed, colDiskUsed, colLogRateUsed, colCreated, colUpdated, colBuildpacks, colBuildpacksVersion, colStackApp, colStackDroplet, colDropletLastUpdated, colHealthCheck, colHealthCheckInvocationTimeout, colHealthCheckTimeout, colGuid, colProcState, colProcType, colUptime, colInstancePorts, colIsoSeg, colLabels}
var InstanceLevelColumns = []string{colHost, colCpu, colMemUsed, colDiskUsed, colLogRateUsed, colProcState, colProcType, colUptime, colInstancePorts, colIsoSeg}
var DropletColumns = []string{colBuildpacks, colBuildpacksVersion, colStackDroplet, colDropletLastUpdated}

/** listApps - The main function to produce the response. */
func listApps(cliConnection plugin.CliConnection) {
	flaggy.DefaultParser.ShowHelpOnUnexpected = false
	flaggy.DefaultParser.ShowVersionWithVersionFlag = false
	flaggy.String(&conf.FlagAppName, "a", "appname", "Filter the output by the given appname")
	flaggy.Bool(&conf.FlagHideHeaders, "q", "hide-headers", "Hide the headers (and summary) of the output (handy for automated processing), default is false")
	flaggy.Bool(&conf.FlagShowQuotaUsage, "u", "show-quota-usage", "Show the space quota usage, default is false")
	flaggy.Parse()
	if !conf.FlagHideHeaders {
		fmt.Printf("Getting apps for org %s / space %s as %s...\n\n", terminal.EntityNameColor(conf.CurrentOrg.Name), terminal.EntityNameColor(conf.CurrentSpace.Name), terminal.EntityNameColor(conf.CurrentUser))
	}
	conf.AppNameRegex = *regexp.MustCompile(conf.FlagAppName)

	colNames = getRequestedColNames()
	if currentSpace, err := cliConnection.GetCurrentSpace(); err != nil {
		fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get current space: %s", err)))
		os.Exit(1)
	} else {
		conf.CurrentSpace = currentSpace
		// get the apps
		if apps, err := conf.CfClient.Applications.ListAll(conf.CfCtx, &client.AppListOptions{ListOptions: &client.ListOptions{}, SpaceGUIDs: client.Filter{Values: []string{currentSpace.Guid}}}); err != nil {
			fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get apps: %s", err)))
		} else {
			// convert the json response to a map of App keyed by appguid
			for _, app := range apps {
				if conf.AppNameRegex.MatchString(app.Name) {
					appData[app.GUID] = app
				}
			}

			// get the processes
			if unfilteredProcesses, err := conf.CfClient.Processes.ListAll(conf.CfCtx, &client.ProcessListOptions{ListOptions: &client.ListOptions{}, SpaceGUIDs: client.Filter{Values: []string{currentSpace.Guid}}}); err != nil {
				fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get processes: %s", err)))
			} else {
				// filter out those processes that are not in the appData map
				for _, process := range unfilteredProcesses {
					if appData[process.Relationships.App.Data.GUID] != nil {
						processes = append(processes, process)
					}
				}
				var pList ProcessList
				pList = processes
				sort.Sort(pList)
				//
				// optionally get the stats (per instance stats)
				if processStatsRequired(colNames) {
					processStats = getProcessStats(processes)
				}
				//
				// optionally get the droplet data
				if dropletDataRequired(colNames) {
					dropletData = getDropletData(apps)
				}

				table := terminal.NewTable(colNames)
				if conf.FlagHideHeaders {
					table.NoHeaders()
				}
				for _, process := range processes {
					if !(process.Type == "task" && process.Instances == 0) {
						if conf.AppNameRegex.MatchString(appData[process.Relationships.App.Data.GUID].Name) {
							var colValues []string
							for _, colName := range colNames {
								colValues = append(colValues, getColValue(process, colName))
							}
							table.Add(colValues[:]...)
						}
					}
				}
				_ = table.PrintTo(os.Stdout)

				if !conf.FlagHideHeaders {
					fmt.Printf("\n  %s\n", terminal.StoppedColor(getTotals(colNames)))
				}

				if conf.FlagShowQuotaUsage {
					if currentSpace, err = cliConnection.GetCurrentSpace(); err != nil {
						fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get current space: %s", err)))
					} else {
						if space, err := conf.CfClient.Spaces.Get(context.Background(), currentSpace.Guid); err != nil {
							fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get space: %s", err)))
						} else {
							if space.Relationships.Quota.Data != nil { // only if the space has a quota
								if spaceQuota, err := conf.CfClient.SpaceQuotas.Get(context.Background(), space.Relationships.Quota.Data.GUID); err != nil {
									fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get space_quota: %s", err)))
								} else {
									appInstancesQuota := *spaceQuota.Apps.TotalInstances
									serviceInstancesQuota := *spaceQuota.Services.TotalServiceInstances
									routesQuota := *spaceQuota.Routes.TotalRoutes

									tableColumns := []string{"Quota", "Usage", "Allocation", "Quota", "Quota %"}
									table = terminal.NewTable(tableColumns)

									memPerc := 0
									memQuota := *spaceQuota.Apps.TotalMemoryInMB
									if memQuota != 0 {
										memPerc = 100 * totalMemory / memQuota
									}
									memPercColored := terminal.SuccessColor(fmt.Sprintf("%7s", strconv.Itoa(memPerc)))
									if memPerc > 80 {
										memPercColored = terminal.FailureColor(fmt.Sprintf("%7s", strconv.Itoa(memPerc)))
									}

									logPerc := 0
									logQuota := *spaceQuota.Apps.LogRateLimitInBytesPerSecond
									if logQuota != 0 {
										logPerc = 100 * totalLog / logQuota
									}
									logPercColored := terminal.SuccessColor(fmt.Sprintf("%7s", strconv.Itoa(logPerc)))
									if logPerc > 80 {
										logPercColored = terminal.FailureColor(fmt.Sprintf("%7s", strconv.Itoa(logPerc)))
									}

									appInstancesPerc := 0
									if appInstancesQuota != 0 {
										appInstancesPerc = 100 * totalInstances / appInstancesQuota
									}
									appInstancesPercColored := terminal.SuccessColor(fmt.Sprintf("%7s", strconv.Itoa(appInstancesPerc)))
									if appInstancesPerc > 80 {
										appInstancesPercColored = terminal.FailureColor(fmt.Sprintf("%7s", strconv.Itoa(appInstancesPerc)))
									}
									table.Add("app instances", fmt.Sprintf("%5d", totalInstances), "        -", fmt.Sprintf("%5d", appInstancesQuota), appInstancesPercColored)

									if serviceInstances, err := conf.CfClient.ServiceInstances.ListAll(context.Background(), &client.ServiceInstanceListOptions{ListOptions: &client.ListOptions{}, SpaceGUIDs: client.Filter{Values: []string{currentSpace.Guid}}}); err != nil {
										fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get service instances: %s", err)))
									} else {
										serviceInstancesPerc := 0
										if serviceInstancesQuota != 0 {
											serviceInstancesPerc = 100 * len(serviceInstances) / serviceInstancesQuota
										}
										serviceInstancesPercColored := terminal.SuccessColor(fmt.Sprintf("%7s", strconv.Itoa(serviceInstancesPerc)))
										if serviceInstancesPerc > 80 {
											serviceInstancesPercColored = terminal.FailureColor(fmt.Sprintf("%7s", strconv.Itoa(serviceInstancesPerc)))
										}
										table.Add("service instances", fmt.Sprintf("%5d", len(serviceInstances)), "        -", fmt.Sprintf("%5d", serviceInstancesQuota), serviceInstancesPercColored)
									}

									if routes, err := conf.CfClient.Routes.ListAll(context.Background(), &client.RouteListOptions{ListOptions: &client.ListOptions{}, SpaceGUIDs: client.Filter{Values: []string{currentSpace.Guid}}}); err != nil {
										fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get routes: %s", err)))
									} else {
										routesPerc := 0
										if routesQuota != 0 {
											routesPerc = 100 * len(routes) / routesQuota
										}
										routesPercColored := terminal.SuccessColor(fmt.Sprintf("%7s", strconv.Itoa(routesPerc)))
										if routesPerc > 80 {
											routesPercColored = terminal.FailureColor(fmt.Sprintf("%7s", strconv.Itoa(routesPerc)))
										}
										table.Add("routes", fmt.Sprintf("%5d", len(routes)), "        -", fmt.Sprintf("%5d", routesQuota), routesPercColored)
									}

									table.Add("memory", fmt.Sprintf("%5s", getFormattedUnit(totalMemoryUsed*1024*1024)), fmt.Sprintf("%10s", getFormattedUnit(totalMemory*1024*1024)), fmt.Sprintf("%5s", getFormattedUnit(memQuota*1024*1024)), memPercColored)
									table.Add("log_rate", fmt.Sprintf("%5s", getFormattedUnit(totalLogUsed)), fmt.Sprintf("%10s", getFormattedUnit(totalLog)), fmt.Sprintf("%5s", getFormattedUnit(logQuota)), logPercColored)

									_ = table.PrintTo(os.Stdout)
								}
							} else {
								fmt.Printf("No space quota found for space %s\n", terminal.EntityNameColor(conf.CurrentSpace.Name))
							}
						}
					}
				}
			}
		}
	}
}

/** getTotals - Get all totals for the apps in the space, like total # of apps and total memory usage. */
func getTotals(colNames []string) string {
	for _, process := range processes {
		if conf.AppNameRegex.MatchString(appData[process.Relationships.App.Data.GUID].Name) {
			if !(process.Type == "task" && process.Instances == 0) {
				totalApps++
				if appData[process.Relationships.App.Data.GUID].State == "STARTED" {
					totalInstances = totalInstances + process.Instances
					totalAppsStarted++
					totalMemory = totalMemory + process.MemoryInMB*process.Instances
					totalDisk = totalDisk + process.DiskInMB*process.Instances
					totalLog = totalLog + process.LogRateLimitInBytesPerSecond*process.Instances
					if processStats[process.GUID] != nil {
						for _, stat := range processStats[process.GUID].Stats {
							totalDiskUsed = totalDiskUsed + stat.Usage.Disk/1024/1024
							totalLogUsed = totalLogUsed + stat.Usage.LogRate
							totalMemoryUsed = totalMemoryUsed + stat.Usage.Memory/1024/1024
							totalCpuUsed = totalCpuUsed + stat.Usage.CPU*100
						}
					}
				}
			}
		}
	}
	if totalApps > 0 {
		memPerc := 0
		if totalMemory != 0 {
			memPerc = 100 * totalMemoryUsed / totalMemory
		}
		diskPerc := 0
		if totalDisk != 0 {
			diskPerc = 100 * totalDiskUsed / totalDisk
		}
		logPerc := 0
		if totalLog != 0 {
			logPerc = 100 * totalLogUsed / totalLog
			if logPerc < 0 {
				logPerc = 0
			}
		}
		if processStatsRequired(colNames) {
			// we only have the "used" statistics if we requested at least one instance level column, if not we provide less statistics
			return fmt.Sprintf("%d apps (%d started), %d running instances, Memory(MB): requested:%s, used:%s (%2.0d%%), Cpu %4.0f%%, Disk(MB): requested:%s, used:%s (%2.0d%%), LogRate(BPS): requested:%s, used:%s (%2.0d%%)", totalApps, totalAppsStarted, totalInstances, getFormattedUnit(totalMemory*1024*1024), getFormattedUnit(totalMemoryUsed*1024*1024), memPerc, totalCpuUsed, getFormattedUnit(totalDisk*1024*1024), getFormattedUnit(totalDiskUsed*1024*1024), diskPerc, getFormattedUnit(totalLog), getFormattedUnit(totalLogUsed), logPerc)
		} else {
			return fmt.Sprintf("%d apps (%d started), %d running instances, Memory(MB): requested:%s, Cpu %4.0f%%, Disk(MB): requested:%s, LogRate(BPS):%s", totalApps, totalAppsStarted, totalInstances, getFormattedUnit(totalMemory*1024*1024), totalCpuUsed, getFormattedUnit(totalDisk*1024*1024), getFormattedUnit(totalLogUsed))
		}
	} else {
		return ""
	}
}

/** processStatsRequired - If we want at least one instance level column, we need the app process stats (and we have to make a lot more http calls if the space has a lot of apps) */
func processStatsRequired(colNames []string) bool {
	var isProcessColumn = false
	for _, colName := range colNames {
		for _, processColumn := range InstanceLevelColumns {
			if colName == processColumn {
				isProcessColumn = true
			}
		}
	}
	return isProcessColumn
}

func dropletDataRequired(colNames []string) bool {
	var isDropletColumn = false
	for _, colName := range colNames {
		for _, dropletColumn := range DropletColumns {
			if colName == dropletColumn {
				isDropletColumn = true
			}
		}
	}
	return isDropletColumn
}

/** getRequestedColNames - Find out what the desired columns are specified in the envvar CF_COLS, or use the default set of columns */
func getRequestedColNames() []string {
	requestedColumns := os.Getenv("CF_COLS")
	if requestedColumns == "" {
		return DefaultColumns
	}
	if requestedColumns == "ALL" {
		return ValidColumns
	}
	customColNames := strings.Split(requestedColumns, ",")
	//
	// validate if invalid column names have been requested (if so, abort), and also check if instance level columns are present (if so, add Ix column)
	for _, customColName := range customColNames {
		isCustomColumnValid := false
		for _, validColumn := range ValidColumns {
			if customColName == validColumn {
				isCustomColumnValid = true
			}
		}
		if !isCustomColumnValid {
			fmt.Println(terminal.FailureColor(fmt.Sprintf("Invalid column in CF_COLS envvar : %s.", customColName)))
			fmt.Printf("Valid column names are: %s", strings.Join(ValidColumns, ","))
			os.Exit(1)
		}
	}
	for _, customColName := range customColNames {
		isInstanceLevelColumnRequested := false
		for _, instanceColumn := range InstanceLevelColumns {
			if customColName == instanceColumn {
				isInstanceLevelColumnRequested = true
			}
		}
		//
		// check if we have instance level columns, if so, we add an extra "ix" column to indicate which app index we have
		if isInstanceLevelColumnRequested {
			return strings.Split(fmt.Sprintf("%s,%s", colIx, requestedColumns), ",")
		}
	}
	return customColNames
}

/** - getColValue - Get the value of the given column.*/
func getColValue(process *resource.Process, colName string) string {
	var column string
	// per app instance columns
	if isInstanceColumn(colName) {
		for statsIndex, stats := range processStats[process.GUID].Stats {
			if appData[process.Relationships.App.Data.GUID].State != "STOPPED" {
				switch colName {
				case colIx:
					column = fmt.Sprintf("%s%d\n", column, statsIndex)
				case colHost:
					column = fmt.Sprintf("%s%s\n", column, stats.Host)
				case colCpu:
					column = fmt.Sprintf("%s%5.1f\n", column, stats.Usage.CPU*100)
				case colMemUsed:
					// calculate and color the memory used percentage
					usedMem := stats.Usage.Memory / 1024 / 1024
					memPercent := 100 * usedMem / process.MemoryInMB
					memPercentColored := terminal.SuccessColor(fmt.Sprintf("%2s", strconv.Itoa(memPercent)))
					if memPercent < 25 {
						memPercentColored = terminal.AdvisoryColor(fmt.Sprintf("%2s", strconv.Itoa(memPercent)))
					}
					if memPercent > 90 {
						memPercentColored = terminal.FailureColor(fmt.Sprintf("%2s", strconv.Itoa(memPercent)))
					}
					column = fmt.Sprintf("%s%4s (%s%%)\n", column, getFormattedUnit(usedMem*1024*1024), memPercentColored)
				case colDiskUsed:
					// calculate and color the memory used percentage
					usedDisk := stats.Usage.Disk / 1024 / 1024
					diskPercent := 100 * usedDisk / process.DiskInMB
					diskPercentColored := terminal.SuccessColor(fmt.Sprintf("%2s", strconv.Itoa(diskPercent)))
					if diskPercent < 25 {
						diskPercentColored = terminal.AdvisoryColor(fmt.Sprintf("%2s", strconv.Itoa(diskPercent)))
					}
					if diskPercent > 90 {
						diskPercentColored = terminal.FailureColor(fmt.Sprintf("%2s", strconv.Itoa(diskPercent)))
					}
					column = fmt.Sprintf("%s%4s (%s%%)\n", column, getFormattedUnit(usedDisk*1024*1024), diskPercentColored)
				case colLogRateUsed:
					// calculate and color the log used percentage
					usedLog := stats.Usage.LogRate
					if process.LogRateLimitInBytesPerSecond == -1 || process.LogRateLimitInBytesPerSecond == 0 { // unlimited or undefined log rate
						column = fmt.Sprintf("%s%6s\n", column, getFormattedUnit(usedLog))
					} else {
						logPercent := 100 * usedLog / process.LogRateLimitInBytesPerSecond
						logPercentColored := terminal.SuccessColor(fmt.Sprintf("%2s", strconv.Itoa(logPercent)))
						if logPercent > 80 {
							logPercentColored = terminal.FailureColor(fmt.Sprintf("%2s", strconv.Itoa(logPercent)))
						}
						column = fmt.Sprintf("%s%4s (%s%%)\n", column, getFormattedUnit(usedLog), logPercentColored)
					}
				case colProcState:
					if appData[process.Relationships.App.Data.GUID].State == "STARTED" && (stats.State == "CRASHED" || stats.State == "DOWN") {
						column = fmt.Sprintf("%s%s\n", column, terminal.FailureColor(strings.ToLower(stats.State)))
					} else {
						if appData[process.Relationships.App.Data.GUID].State == "STOPPED" && stats.State == "DOWN" {
							column = fmt.Sprintf("%s%s\n", column, terminal.EntityNameColor(strings.ToLower(stats.State)))
						} else {
							if appData[process.Relationships.App.Data.GUID].State == "STARTED" && stats.State == "STARTING" {
								column = fmt.Sprintf("%s%s\n", column, terminal.EntityNameColor(strings.ToLower(stats.State)))
							} else {
								column = fmt.Sprintf("%s%s\n", column, terminal.SuccessColor(strings.ToLower(stats.State)))
							}
						}
					}
				case colProcType:
					column = fmt.Sprintf("%s%8s\n", column, process.Type)
				case colUptime:
					column = fmt.Sprintf("%s%12s\n", column, getFormattedElapsedTime(stats.Uptime))
				case colInstancePorts:
					var instancePorts []string
					for _, port := range stats.InstancePorts {
						if port["external_tls_proxy_port"] != 0 && port["internal"] != 2222 {
							instancePorts = append(instancePorts, fmt.Sprintf("%d", port["external_tls_proxy_port"]))
						}
					}
					column = fmt.Sprintf("%s%s\n", column, strings.Join(instancePorts, ","))
				case colIsoSeg:
					if stats.IsolationSegment != nil {
						column = fmt.Sprintf("%s%s\n", column, strings.ToLower(*stats.IsolationSegment))
					}
				}
			}
		}
	} else {
		// other columns (per app, not per app instance)
		switch colName {
		case colAppName:
			return appData[process.Relationships.App.Data.GUID].Name
		case colGuid:
			return appData[process.Relationships.App.Data.GUID].GUID
		case colState:
			if appData[process.Relationships.App.Data.GUID].State == "STOPPED" {
				return terminal.StoppedColor(strings.ToLower(appData[process.Relationships.App.Data.GUID].State))
			}
			return terminal.SuccessColor(strings.ToLower(appData[process.Relationships.App.Data.GUID].State))
		case colMemory:
			return fmt.Sprintf("%6s", getFormattedUnit(process.MemoryInMB*1024*1024))
		case colLogRate:
			return fmt.Sprintf("%6s", getFormattedUnit(process.LogRateLimitInBytesPerSecond))
		case colDisk:
			return fmt.Sprintf("%6s", getFormattedUnit(process.DiskInMB*1024*1024))
		case colType:
			return fmt.Sprintf("%4s", process.Type)
		case colInstances:
			return fmt.Sprintf("%5d", process.Instances)
		case colCreated:
			return appData[process.Relationships.App.Data.GUID].CreatedAt.Format(time.RFC3339)
		case colUpdated:
			return appData[process.Relationships.App.Data.GUID].UpdatedAt.Format(time.RFC3339)
		case colBuildpacks:
			actualType, ok := appData[process.Relationships.App.Data.GUID].Lifecycle.Data.(*resource.BuildpackLifecycle)
			if !ok {
				return "<DOCKER>"
			}
			if len(actualType.Buildpacks) > 0 {
				var names []string
				for _, bp := range actualType.Buildpacks {
					names = append(names, strings.ReplaceAll(bp, "_buildpack", ""))
				}
				return strings.Join(names, ",")
			}
			// no buildpacks explicitly configured (auto-detected), use the buildpacks detected during staging
			if droplet := dropletData[process.Relationships.App.Data.GUID]; droplet != nil && len(droplet.Buildpacks) > 0 {
				var names []string
				for _, bp := range droplet.Buildpacks {
					name := bp.Name
					if name == "" {
						name = bp.BuildpackName
					}
					names = append(names, strings.ReplaceAll(name, "_buildpack", ""))
				}
				return strings.Join(names, ",")
			}
			return "-"
		case colBuildpacksVersion:
			if droplet := dropletData[process.Relationships.App.Data.GUID]; droplet != nil && len(droplet.Buildpacks) > 0 {
				var versions []string
				for _, bp := range droplet.Buildpacks {
					if bp.Version == "" {
						versions = append(versions, "-")
					} else {
						versions = append(versions, bp.Version)
					}
				}
				return strings.Join(versions, ",")
			}
			return "-"
		case colStackApp:
			if actualType, ok := appData[process.Relationships.App.Data.GUID].Lifecycle.Data.(*resource.BuildpackLifecycle); ok {
				return actualType.Stack
			}
			return "<DOCKER>"
		case colStackDroplet:
			if droplet := dropletData[process.Relationships.App.Data.GUID]; droplet != nil {
				return droplet.Stack
			}
			return "-"
		case colDropletLastUpdated:
			if droplet := dropletData[process.Relationships.App.Data.GUID]; droplet != nil {
				return droplet.UpdatedAt.Format(time.RFC3339)
			}
			return "-"
		case colHealthCheck:
			return fmt.Sprintf("%11s", process.HealthCheck.Type)
		case colHealthCheckInvocationTimeout:
			var invocTmoutStr = "-"
			if invocTmout := process.HealthCheck.Data.InvocationTimeout; invocTmout != nil {
				invocTmoutStr = fmt.Sprintf("%v", process.HealthCheck.Data.InvocationTimeout)
			}
			return invocTmoutStr
		case colHealthCheckTimeout:
			var tmoutStr = "-"
			if tmout := process.HealthCheck.Data.Timeout; tmout != nil {
				tmoutStr = fmt.Sprintf("%v", process.HealthCheck.Data.Timeout)
			}
			return tmoutStr
		case colLabels:
			if metadata := appData[process.Relationships.App.Data.GUID].Metadata; metadata != nil && len(metadata.Labels) > 0 {
				var labels []string
				for key, value := range metadata.Labels {
					if value != nil {
						labels = append(labels, fmt.Sprintf("%s=%s", key, *value))
					} else {
						labels = append(labels, key)
					}
				}
				sort.Strings(labels)
				return strings.Join(labels, ",")
			}
			return "-"
		}
	}
	return strings.TrimRight(column, "\n")
}

/** isInstanceColumn - Return true if the given column name is an instance column (and requires us to call the /stats for all processes) */
func isInstanceColumn(name string) bool {
	if name == colIx {
		return true
	}
	return slices.Contains(InstanceLevelColumns, name)
}

/** getProcessStats - Iterate over all processes and get the stats from them (concurrently) */
func getProcessStats(processes []*resource.Process) map[string]*resource.ProcessStats {
	concurrencyCounterP = &concurrencyCounter
	for _, process := range processes {
		if conf.AppNameRegex.MatchString(appData[process.Relationships.App.Data.GUID].Name) {
			if !(process.Type == "task" && process.Instances == 0) {
				atomic.AddInt32(concurrencyCounterP, 1)
				// throttle a bit:
				time.Sleep(time.Millisecond * 25 * time.Duration(atomic.LoadInt32(concurrencyCounterP)))
				go getProcessStat(process)
			}
		}
	}

	// wait for all routines to end:
	for {
		time.Sleep(time.Millisecond * 100)
		if atomic.LoadInt32(concurrencyCounterP) == 0 {
			break
		}
	}
	return processStats
}

func getDropletData(apps []*resource.App) map[string]*resource.Droplet {
	droplets := make(map[string]*resource.Droplet)
	for _, app := range apps {
		if conf.AppNameRegex.MatchString(app.Name) {
			if app.Relationships.CurrentDroplet.Data != nil {
				if droplet, err := conf.CfClient.Droplets.Get(conf.CfCtx, app.Relationships.CurrentDroplet.Data.GUID); err != nil {
					fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get droplet for %s: %s", app.Name, err)))
				} else {
					droplets[app.GUID] = droplet
				}
			}
		}
	}
	return droplets
}

/** getProcessStat - Perform a http request to get the stats. This function is called concurrently. */
func getProcessStat(process *resource.Process) {
	defer atomic.AddInt32(concurrencyCounterP, -1)
	if stat, err := conf.CfClient.Processes.GetStats(conf.CfCtx, process.GUID); err != nil {
		fmt.Println(terminal.FailureColor(fmt.Sprintf("failed to get process stats for %s: %s", appData[process.Relationships.App.Data.GUID].Name, err)))
	} else {
		processMutex.Lock()
		processStats[process.GUID] = stat
		processMutex.Unlock()
	}
}

/** getFormattedUnit - Transform the input (integer) to a string formatted in K, M or G */
func getFormattedUnit(unitValue int) string {
	if unitValue >= 10*1024*1024*1024 {
		return fmt.Sprintf("%dG", unitValue/1024/1024/1024)
	} else if unitValue >= 10*1024*1024 {
		return fmt.Sprintf("%dM", unitValue/1024/1024)
	} else if unitValue >= 10*1024 {
		return fmt.Sprintf("%dK", unitValue/1024)
	} else {
		return fmt.Sprintf("%d", unitValue)
	}
}

/** getFormattedElapsedTime - Transform the input (time in seconds) to a string with number of days, hours, mins and secs, like "1d01h54m10s" */
func getFormattedElapsedTime(timeInSecs int) string {
	days := timeInSecs / 86400
	secsLeft := timeInSecs % 86400
	hours := secsLeft / 3600
	secsLeft = secsLeft % 3600
	mins := secsLeft / 60
	secs := secsLeft % 60
	if days > 0 {
		return fmt.Sprintf("%dd%02dh%02dm%02ds", days, hours, mins, secs)
	} else if hours > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", hours, mins, secs)
	} else if mins > 0 {
		return fmt.Sprintf("%dm%02ds", mins, secs)
	} else {
		return fmt.Sprintf("%ds", secs)
	}
}
