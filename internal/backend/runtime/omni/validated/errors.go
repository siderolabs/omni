// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package validated

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/go-multierror"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const errPrefix = "failed to validate: "

// ErrValidation should be implemented by validation errors.
type ErrValidation interface {
	ValidationError()
}

// IsValidationError checks if err is validation error.
func IsValidationError(err error) bool {
	var i ErrValidation

	if errors.As(err, &i) {
		return true
	}

	sts, ok := status.FromError(err)
	if !ok {
		return false
	}

	return sts.Code() == codes.InvalidArgument && strings.HasPrefix(sts.Message(), errPrefix)
}

//nolint:errname
type eValidation struct {
	error
}

func (e eValidation) ValidationError() {
}

func (e eValidation) GRPCStatus() *status.Status {
	// if the wrapped error is already a status error, return it
	if sts, ok := status.FromError(e.error); ok {
		return sts
	}

	return status.New(codes.InvalidArgument, e.Error())
}

// ValidationError generates error compatible with validated.ErrValidation.
func ValidationError(err error) error {
	if multiErr, ok := errors.AsType[*multierror.Error](err); ok {
		multiErr.Errors = distinct(multiErr.Errors)

		if refused := refusal(multiErr.Errors); refused != nil {
			err = refused
		}
	}

	return eValidation{
		fmt.Errorf("%s%w", errPrefix, err),
	}
}

// refusal returns the error of a validation that refused the request, which answers it on its own.
func refusal(errs []error) error {
	for _, err := range errs {
		if isRefusal(err) {
			return err
		}
	}

	return nil
}

func isRefusal(err error) bool {
	code := status.Code(err)

	return code == codes.Unauthenticated || code == codes.PermissionDenied
}

func distinct(slice []error) []error {
	keys := make(map[string]bool)

	distinctSlice := make([]error, 0, len(slice))

	for _, err := range slice {
		key := err.Error()

		if _, value := keys[key]; !value {
			keys[key] = true

			distinctSlice = append(distinctSlice, err)
		}
	}

	return distinctSlice
}
