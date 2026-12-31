# What AWS would cost for build steps 1 and 2

**Draft by Atlas for sprint 1, item 4. Nothing has been created, and no AWS account is in use.** Prices are for US East (N. Virginia), read from the linked pages on 2026-12-30. Hours of use are estimates.

**Recommendation:** at the end of sprint 1, approve one AWS account with a $75 monthly limit for sprint 2. We expect to use about $20 to $55 of it.

## What we would create

Build steps 1 and 2 of the [software design](software-design.md) prove that a job's machine is closed off, and that none are left behind.

| Item | Monthly cost if on all the time | If on only while testing, about 60 hours |
|---|---:|---:|
| Two small servers, for the host program and the proxy ([$0.0208 an hour each](https://www.doit.com/compute/spot/us-east-1/t3.small)) | $30.37 | $2.50 |
| Two public addresses ([$0.005 an hour each](https://aws.amazon.com/blogs/aws/new-aws-public-ipv4-address-charge-public-ip-insights)) | $7.30 | $0.60 |
| Their disks, 40 GB ([$0.08 per GB](https://aws.amazon.com/ebs/pricing/)) | $3.20 | $3.20 |
| Three saved versions of the base image, up to 60 GB ($0.05 per GB) | $3.00 | $3.00 |
| Test machines, about 120 hours ([$0.096 an hour](https://instances.vantage.sh/aws/ec2/m7i-flex.large) plus disk) | $11.75 | $11.75 |
| **Total** | **$55.62** | **$21.05** |

The 120 hours cover repeated runs of the 100 create-and-delete cycles, a 100-machine boot test in batches of 10, nightly isolation checks and everyday development. Tax, logs and internet traffic are not included. They should be small at this size, but we haven't priced them.

## How we would keep it under $75

AWS budgets can't stop spending the moment a limit is reached. Billing data is refreshed [at least once a day](https://docs.aws.amazon.com/cost-management/latest/userguide/budgets-best-practices.html), so a budget alone reacts late. We would use four layers:

1. **Few machines.** Our own code never runs more than 10 job machines at once. If all 10 were left on, that would cost about $24 a day.
2. **Short lives.** A separate clean-up job deletes any test machine older than two hours.
3. **Narrow permissions.** Agents can create only the two machine sizes above, in one region.
4. **Budget alerts** at $25 and $50. At $75, an automatic action blocks new machines. The first two budgets with actions are [free](https://aws.amazon.com/aws-cost-management/aws-budgets/pricing).

If all of that failed, the bill could still pass $75 before anyone noticed. This is a strong limit, not a guarantee.

## One change to the plan

The design calls for two AWS accounts from the start. We suggest creating only the jobs account now. The second one protects signing keys and the database, and nothing needs those in AWS until step 4. Until then, the control plane runs locally.

New AWS customers can get [up to $200 in credits](https://aws.amazon.com/free/faqs/), which could cover the first months. We haven't checked whether this applies to the product owner's account.

## What the product owner would do

1. Say yes or no to the $75 monthly limit.
2. Create the account themselves and keep its main login. Agents never need it.
3. Give the agents a separate, limited role. Atlas will write out the exact steps and permissions first.

Nothing in AWS is created before all three are done.
