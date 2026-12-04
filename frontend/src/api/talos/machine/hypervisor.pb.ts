/* eslint-disable */
// @ts-nocheck
/*
* This file is a generated Typescript file for GRPC Gateway, DO NOT MODIFY
*/

import * as CommonCommon from "../../common/common.pb"
import * as fm from "../../fetch.pb"

type Absent<T, K extends keyof T> = { [k in Exclude<keyof T, K>]?: undefined };
type OneOf<T> =
  | { [k in keyof T]?: undefined }
  | (
    keyof T extends infer K ?
      (K extends string & keyof T ? { [k in K]: T[K] } & Absent<T, K>
        : never)
    : never);
export type VirtualMachineScreenshotRequest = {
  name?: string
  max_width?: number
  max_height?: number
}


type BaseVNCRequest = {
}

export type VNCRequest = BaseVNCRequest
  & OneOf<{ attach: VNCAttach; data: Uint8Array }>

export type VNCAttach = {
  name?: string
}

export type VNCResponse = {
  data?: Uint8Array
}

export type VirtualMachineStartRequest = {
  name?: string
}

export type VirtualMachineStartResponse = {
}

export type VirtualMachineStopRequest = {
  name?: string
  force?: boolean
}

export type VirtualMachineStopResponse = {
}

export type VirtualMachineRebootRequest = {
  name?: string
  force?: boolean
}

export type VirtualMachineRebootResponse = {
}


type BaseConsoleRequest = {
}

export type ConsoleRequest = BaseConsoleRequest
  & OneOf<{ attach: ConsoleAttach; stdin_data: Uint8Array }>

export type ConsoleAttach = {
  name?: string
}

export type ConsoleResponse = {
  stdout_data?: Uint8Array
}

export class HypervisorService {
  static Start(req: VirtualMachineStartRequest, ...options: fm.fetchOption[]): Promise<VirtualMachineStartResponse> {
    return fm.fetchReq<VirtualMachineStartRequest, VirtualMachineStartResponse>("POST", `/machine.HypervisorService/Start`, req, ...options)
  }
  static Stop(req: VirtualMachineStopRequest, ...options: fm.fetchOption[]): Promise<VirtualMachineStopResponse> {
    return fm.fetchReq<VirtualMachineStopRequest, VirtualMachineStopResponse>("POST", `/machine.HypervisorService/Stop`, req, ...options)
  }
  static Reboot(req: VirtualMachineRebootRequest, ...options: fm.fetchOption[]): Promise<VirtualMachineRebootResponse> {
    return fm.fetchReq<VirtualMachineRebootRequest, VirtualMachineRebootResponse>("POST", `/machine.HypervisorService/Reboot`, req, ...options)
  }
  static Screenshot(req: VirtualMachineScreenshotRequest, entityNotifier: fm.NotifyStreamEntityArrival<CommonCommon.Data>, ...options: fm.fetchOption[]): Promise<void> {
    return fm.fetchStreamingRequest<VirtualMachineScreenshotRequest, CommonCommon.Data>("POST", `/machine.HypervisorService/Screenshot`, req, entityNotifier, ...options)
  }
}