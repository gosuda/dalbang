//go:build linux

package gvx

// TreeMemory lets the external tests walk a fake procfs.
var TreeMemory = treeMemory

// StoreBundle lets the external tests save a bundle without a guest.
var StoreBundle = storeBundle
