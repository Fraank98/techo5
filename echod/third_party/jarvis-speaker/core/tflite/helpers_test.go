package tflite

import (
	"reflect"
	"testing"
)

func tf(shape []int, values ...float32) *Tensor {
	return &Tensor{Type: Float32, Shape: shape, F32: values}
}
func ti(shape []int, values ...int32) *Tensor { return &Tensor{Type: Int32, Shape: shape, I32: values} }
func out() *Tensor                            { return &Tensor{Type: Float32} }
func f32(t *testing.T, name string, got, want []float32) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", name, got, want)
	}
}
func shape(t *testing.T, name string, got, want []int) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", name, got, want)
	}
}
