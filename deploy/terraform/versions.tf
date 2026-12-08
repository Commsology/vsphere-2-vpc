# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/versions.tf; changed: none.

terraform {
  required_version = ">= 1.7"

  required_providers {
    ibm = {
      source  = "IBM-Cloud/ibm"
      version = "~> 2.10"
    }
  }
}

# The provider reads its API key from the IC_API_KEY environment variable. The key is never a Terraform
# variable, so it cannot reach the state file or a tfvars file.
provider "ibm" {
  region = var.region
}
