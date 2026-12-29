package main

import (
	"context"
	"log"
	"os"

	"github.com/GhandyP/adk-go-enterprise-cookbook/internal/adkhelper"
)

func main() {
	if err := adkhelper.Run(
		context.Background(),
		os.Args[1:],
		"case_75_suppliers_procurement",
		"A text-only starting point for suppliers and procurement.",
		"Compare supplier facts and contract excerpts supplied by the user. Summarize differences, renewal risks, and sources without changing contract or supplier records.",
	); err != nil {
		log.Fatal(err)
	}
}
