// SPDX-License-Identifier: Apache-2.0

// Package flowwire holds workfort.flow.v1 messages that Flow serves and that no
// Proto release has yet. worker_tool_vm.proto is what Proto should get. Once a
// release has it, delete this package and import the messages from Proto's flowv1:
// both in one binary would register the same names twice.
package flowwire
