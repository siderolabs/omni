/* eslint-disable */
// @ts-nocheck
/*
* This file is a generated Typescript file for GRPC Gateway, DO NOT MODIFY
*/

import * as fm from "../../fetch.pb"
export type AuthenticateRequest = {
  auth_request_id?: string
}

export type GetAuthRequestRequest = {
  auth_request_id?: string
}

export type GetAuthRequestResponse = {
  cluster?: string
}

export type AuthenticateResponse = {
  redirect_url?: string
  auth_code?: string
}

export class OIDCService {
  static GetAuthRequest(req: GetAuthRequestRequest, ...options: fm.fetchOption[]): Promise<GetAuthRequestResponse> {
    return fm.fetchReq<GetAuthRequestRequest, GetAuthRequestResponse>("POST", `/oidc.OIDCService/GetAuthRequest`, req, ...options)
  }
  static Authenticate(req: AuthenticateRequest, ...options: fm.fetchOption[]): Promise<AuthenticateResponse> {
    return fm.fetchReq<AuthenticateRequest, AuthenticateResponse>("POST", `/oidc.OIDCService/Authenticate`, req, ...options)
  }
}